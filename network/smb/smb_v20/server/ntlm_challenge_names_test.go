package server_test

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/avpair"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1client "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestServerNTLMChallengeAdvertisesConfiguredNames(t *testing.T) {
	tests := []struct {
		name                string
		config              string
		target, dns, forest string
		targetType          flags.NegotiateFlags
		hookTarget          string
	}{
		{
			name: "standalone", config: `{"ServerName":"FILESRV","DNSComputerName":"filesrv.example.test"}`,
			target: "FILESRV", targetType: flags.NTLMSSP_TARGET_TYPE_SERVER,
		},
		{
			name: "domain with forest", config: `{"ServerName":"FILESRV","DomainName":"LAB","DNSComputerName":"filesrv.lab.example.test","DNSDomainName":"lab.example.test","DNSForestName":"example.test"}`,
			target: "LAB", dns: "lab.example.test", forest: "example.test", targetType: flags.NTLMSSP_TARGET_TYPE_DOMAIN,
		},
		{
			name: "domain without forest", config: `{"ServerName":"FILESRV","DomainName":"LAB","DNSDomainName":"lab.example.test"}`,
			target: "LAB", dns: "lab.example.test", targetType: flags.NTLMSSP_TARGET_TYPE_DOMAIN,
		},
		{name: "unknown names", config: `{}`},
		{
			name: "hook supplies target", config: `{}`, hookTarget: "HOOKDOM",
			target: "HOOKDOM", targetType: flags.NTLMSSP_TARGET_TYPE_DOMAIN,
		},
	}
	engines := []struct {
		name    string
		connect func(*testing.T, string, func(*spnego.AcceptContext))
	}{
		{"SMB1", signedSMB1ChallengeNames},
		{"SMB3.1.1", signedSMB2ChallengeNames},
	}
	for _, engine := range engines {
		t.Run(engine.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					wire := make(chan []byte, 1)
					engine.connect(t, tt.config, func(ctx *spnego.AcceptContext) {
						if tt.hookTarget != "" {
							ctx.TargetName = tt.hookTarget
						}
						lookup := ctx.CredentialLookup
						ctx.CredentialLookup = func(domain, username string) ([16]byte, bool) {
							wire <- bytes.Clone(ctx.ChallengeMessageBytes)
							return lookup(domain, username)
						}
					})
					var token challenge.ChallengeMessage
					select {
					case data := <-wire:
						if _, err := token.Unmarshal(data); err != nil {
							t.Fatal(err)
						}
					default:
						t.Fatal("no authenticated NTLM exchange was recorded")
					}
					const targetTypes = flags.NTLMSSP_TARGET_TYPE_SERVER | flags.NTLMSSP_TARGET_TYPE_DOMAIN
					if got := utf16.DecodeUTF16LE(token.TargetName); got != tt.target ||
						token.NegotiateFlags&targetTypes != tt.targetType {
						t.Errorf("TargetName %q and flags %#x, want %q and %#x",
							got, uint32(token.NegotiateFlags&targetTypes), tt.target, uint32(tt.targetType))
					}
					pairs, err := targetinfo.ParseTargetInfo(token.TargetInfo)
					if err != nil {
						t.Fatal(err)
					}
					for _, want := range []struct {
						id    avpair.AvId
						value string
					}{{avpair.MsvAvDnsDomainName, tt.dns}, {avpair.MsvAvDnsTreeName, tt.forest}} {
						value, present := pairs[want.id]
						if got := utf16.DecodeUTF16LE(value); got != want.value || present != (want.value != "") {
							t.Errorf("%s = %q (present %v), want %q", want.id, got, present, want.value)
						}
					}
				})
			}
		})
	}
}

func signedSMB1ChallengeNames(t *testing.T, config string, observe func(*spnego.AcceptContext)) {
	t.Helper()
	cfg := smb1.Config{
		SigningPolicy:   smb1.SigningRequired,
		Authenticator:   smb1.StaticAccounts(smb1.Account{Domain: "LAB", Username: "alice", NTHash: nt.NTHash("Passw0rd!")}),
		OnAcceptContext: observe,
	}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := smb1.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	t.Cleanup(func() { _ = srv.Close() })

	ip := net.IPv4(127, 0, 0, 1)
	c := smb1client.NewClientUsingTCPTransport(ip, listener.Addr().(*net.TCPAddr).Port)
	t.Cleanup(func() { c.Disconnect() })
	if err := c.Connect(ip, listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	if !c.Connection.IsSigningActive {
		t.Fatal("SMB1 message signing is inactive")
	}
	if _, err := c.Echo([]byte("test")); err != nil {
		t.Fatal(err)
	}
}

func signedSMB2ChallengeNames(t *testing.T, config string, observe func(*spnego.AcceptContext)) {
	t.Helper()
	cfg := server.Config{
		RequireSigning:  true,
		Authenticator:   smb1.StaticAccounts(smb1.Account{Domain: "LAB", Username: "alice", NTHash: nt.NTHash("Passw0rd!")}),
		OnAcceptContext: observe,
	}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := server.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.AddShare(&server.Share{Name: "files", FS: smb1.NewMemoryFileSystem("FILES")}); err != nil {
		t.Fatal(err)
	}
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	t.Cleanup(func() { _ = srv.Close() })

	c, err := dial(t, listener.Addr().(*net.TCPAddr).Port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Session.SigningActive {
		t.Fatal("SMB2 message signing is inactive")
	}
	if err := c.Echo(); err != nil {
		t.Fatal(err)
	}
}
