package client_test

import (
	"runtime"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

type ntlmVersionSMB1Peer struct {
	ntlmSetupServer
	identity [][2]string
}

func (p *ntlmVersionSMB1Peer) Send(data []byte) (int, error) {
	req := message.NewMessage()
	if err := req.Unmarshal(data); err != nil {
		return 0, err
	}
	setup := req.Command.(*commands.SessionSetupAndxRequest)
	p.identity = append(p.identity, [2]string{string(setup.NativeOS), string(setup.NativeLanMan)})
	return p.ntlmSetupServer.Send(data)
}

func TestSMB1DefaultsDescribeTheClientWithoutNTLMVersion(t *testing.T) {
	for _, custom := range []bool{false, true} {
		name := "default identity"
		if custom {
			name = "caller identity"
		}
		t.Run(name, func(t *testing.T) {
			peer := &ntlmVersionSMB1Peer{ntlmSetupServer: ntlmSetupServer{uid: 0x0A00}}
			c := ntlmSetupClient(client.SigningStateDisabled)
			c.Transport = peer
			want := [2]string{runtime.GOOS, "Manticore"}
			if custom {
				want = [2]string{"custom platform", "custom client"}
				c.NativeOS, c.NativeLanMan = want[0], want[1]
			}
			if err := c.SessionSetup(&credentials.Credentials{Domain: "LAB", Username: "alice", Password: "pw"}); err != nil {
				t.Fatal(err)
			}
			if len(peer.identity) != 2 {
				t.Fatalf("got %d SMB1 session setup legs", len(peer.identity))
			}
			for leg, got := range peer.identity {
				if got != want {
					t.Errorf("SMB1 identity on leg %d = %q, want %q", leg+1, got, want)
				}
			}
			if peer.accept.Negotiate.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || peer.accept.Negotiate.Version != nil {
				t.Error("SMB1 NEGOTIATE offered a hardcoded NTLM Version")
			}
			if peer.accept.Authenticate.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || peer.accept.Authenticate.Version != nil {
				t.Error("SMB1 AUTHENTICATE advertised a hardcoded NTLM Version")
			}
			if len(peer.accept.Negotiate.DomainName)+len(peer.accept.Negotiate.Workstation) != 0 {
				t.Error("SMB1 NEGOTIATE sent client identity fields that were previously omitted")
			}
		})
	}
}
