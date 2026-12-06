package rpcpipe

import (
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	srvsvcfunctions "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0/functions"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	rpcclient "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/client"
	rpcsmb "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport/smb"
	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smbclient "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

func TestNetrServerGetInfoUsesVerifiedSMBIdentity(t *testing.T) {
	const password = "unit-srvsvc-password"
	const comment = "public server comment"
	configuration := &mssrvs.SERVER_INFO_102{
		Sv102Comment: "different level 102 comment", Sv102Users: 60, Sv102Disc: 17, Sv102Hidden: 1,
		Sv102Announce: 44, Sv102Anndelta: 15, Sv102Licenses: 2, Sv102Userpath: ndr.WSTR(`C:\Configured`),
	}
	configured := *configuration
	authorize := func(domain, username string, opnum uint16, level uint32) bool {
		return domain == "LAB" && username == "admin" && opnum == srvsvc.OpnumNetrServerGetInfo && level == 102
	}
	options := privilegedServerInfoOptions(authorize, configuration)
	if field := reflect.ValueOf(&options).Elem().FieldByName("ServerComment"); field.IsValid() {
		field.SetString(comment)
	}
	config := server.Config{
		SigningPolicy: server.SigningRequired,
		Authenticator: server.StaticAccounts(
			server.Account{Domain: "LAB", Username: "admin", NTHash: nt.NTHash(password)},
			server.Account{Domain: "LAB", Username: "analyst", NTHash: nt.NTHash(password)},
			server.Account{Domain: "OTHER", Username: "admin", NTHash: nt.NTHash(password)},
		),
	}
	handler := New(options)
	configuration.Sv102Users = 67
	address := startSrvsvcAuthorizationServer(t, config, handler)

	t.Run("authorized signed caller", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
		info, err := srvsvcfunctions.NetrServerGetInfo(rpc, "REQUESTED", 102)
		if err != nil {
			t.Fatalf("privileged level 102 for the verified caller: %v", err)
		}
		want := configured
		want.Sv102PlatformId, want.Sv102Name = 500, "REQUESTED"
		want.Sv102VersionMajor, want.Sv102VersionMinor, want.Sv102Type = 12, 3, 2
		want.Sv102Comment, want.Sv102Licenses = comment, 0
		if info.Tag != 102 || info.ServerInfo102 == nil || *info.ServerInfo102 != want {
			t.Errorf("unexpected level 102 metadata: %+v", info.ServerInfo102)
		}
	})
	t.Run("basic level uses the same public comment", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "analyst", password, true)
		info, err := srvsvcfunctions.NetrServerGetInfo(rpc, "", 101)
		if err != nil || info.ServerInfo101 == nil || info.ServerInfo101.Sv101Comment != comment {
			t.Fatalf("level 101 did not return the configured public comment: %+v, %v", info.ServerInfo101, err)
		}
	})
	for _, tc := range []struct{ domain, username string }{{"LAB", "analyst"}, {"OTHER", "admin"}} {
		t.Run(tc.domain+"-"+tc.username, func(t *testing.T) {
			rpc := bindSrvsvcAuthorizationClient(t, address, tc.domain, tc.username, password, true)
			assertSrvsvcAuthorizationDenied(t, rpc)
		})
	}
	t.Run("peer label cannot authorize", func(t *testing.T) {
		pipe, err := handler.OpenPipeForPeer("srvsvc", `LAB\admin`)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pipe.Close() })
		rpc := &pipeInvoker{t: t, pipe: "srvsvc", session: pipe}
		rpc.bind(srvsvcSyntax())
		assertSrvsvcAuthorizationDenied(t, rpc)
	})
	t.Run("guest claim cannot authorize", func(t *testing.T) {
		guestServer := startSrvsvcAuthorizationServer(t, server.Config{
			SigningPolicy: server.SigningEnabled, AllowGuest: true,
		}, handler)
		rpc := bindSrvsvcAuthorizationClient(t, guestServer, "LAB", "admin", password, false)
		assertSrvsvcAuthorizationDenied(t, rpc)
	})
	t.Run("anonymous session cannot authorize", func(t *testing.T) {
		anyAccount := func(_, _ string, _ uint16, _ uint32) bool { return true }
		anonymousHandler := New(privilegedServerInfoOptions(anyAccount, &configured))
		anonymousServer := startSrvsvcAuthorizationServer(t, server.Config{
			SigningPolicy: server.SigningEnabled, AllowAnonymous: true,
		}, anonymousHandler)
		rpc := bindSrvsvcAuthorizationClient(t, anonymousServer, "", "", "", false)
		assertSrvsvcAuthorizationDenied(t, rpc)
	})
	for _, tc := range []struct {
		name    string
		options Options
	}{
		{"no authorization policy", privilegedServerInfoOptions(nil, &configured)},
		{"no configured metadata", privilegedServerInfoOptions(authorize, nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address := startSrvsvcAuthorizationServer(t, config, New(tc.options))
			rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
			assertSrvsvcAuthorizationDenied(t, rpc)
		})
	}
}

func privilegedServerInfoOptions(authorize func(string, string, uint16, uint32) bool, info *mssrvs.SERVER_INFO_102) Options {
	options := Options{ServerName: "LABSERVER", VersionMajor: 12, VersionMinor: 3}
	// Exercise the signed wire path on main too, where the configuration fields
	// are absent and even the authenticated administrator is refused.
	value := reflect.ValueOf(&options).Elem()
	if field := value.FieldByName("AuthorizeSrvsvc"); field.IsValid() {
		field.Set(reflect.ValueOf(authorize))
	}
	if field := value.FieldByName("ServerInfo102"); field.IsValid() {
		field.Set(reflect.ValueOf(info))
	}
	return options
}

func startSrvsvcAuthorizationServer(t *testing.T, config server.Config, handler *Handler) *net.TCPAddr {
	t.Helper()
	srv, err := server.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.AddShare(&server.Share{Name: "IPC$", Type: server.ShareTypeNamedPipe, Pipes: handler}); err != nil {
		t.Fatal(err)
	}
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(listener) }()
	return listener.Addr().(*net.TCPAddr)
}

func bindSrvsvcAuthorizationClient(t *testing.T, address *net.TCPAddr, domain, user, password string, signing bool) *rpcclient.Client {
	t.Helper()
	account, err := credentials.NewCredentials(domain, user, password, "")
	if err != nil {
		t.Fatal(err)
	}
	smb := smbclient.NewClientUsingTCPTransport(address.IP, address.Port)
	t.Cleanup(func() { smb.Disconnect() })
	if err := smb.Connect(address.IP, address.Port); err != nil {
		t.Fatal(err)
	}
	if err := smb.SessionSetup(account); err != nil {
		t.Fatal(err)
	}
	if smb.Connection.IsSigningActive != signing {
		t.Fatalf("SMB signing active = %v, want %v", smb.Connection.IsSigningActive, signing)
	}
	if err := smb.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}
	rpc := rpcclient.NewClient(rpcsmb.New(smb, "srvsvc"))
	t.Cleanup(func() { _ = rpc.Close() })
	if err := rpc.Bind(srvsvc.SyntaxID()); err != nil {
		t.Fatal(err)
	}
	return rpc
}

func assertSrvsvcAuthorizationDenied(t *testing.T, rpc ndr.Invoker) {
	t.Helper()
	info, err := srvsvcfunctions.NetrServerGetInfo(rpc, "", 102)
	if err == nil || !strings.Contains(err.Error(), "ERROR_ACCESS_DENIED") || info.ServerInfo102 != nil {
		t.Fatalf("expected denied level 102 without metadata, got %+v and %v", info.ServerInfo102, err)
	}
}
