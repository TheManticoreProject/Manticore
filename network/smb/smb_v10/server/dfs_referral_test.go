package server

import (
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	smb1client "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/subcommands"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func dfsReferralClient(t *testing.T, ipc *Share) *smb1client.Client {
	t.Helper()

	config := conformanceConfig(SigningDisabled)
	config.DomainName = "LAB"
	srv, transport := pipedServer(t, config)
	if err := srv.AddShare(&Share{Name: "files", Type: ShareTypeDisk, FS: NewMemoryFileSystem("FILES")}); err != nil {
		t.Fatal(err)
	}
	if ipc != nil {
		if err := srv.AddShare(ipc); err != nil {
			t.Fatal(err)
		}
	}
	client := smb1client.NewFromTransport(transport, net.IPv4(127, 0, 0, 1), 445)
	if err := client.Negotiate(); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials(captureDomain, captureUsername, capturePassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	return client
}

func TestDFSReferralOnIPC(t *testing.T) {
	client := dfsReferralClient(t, &Share{Name: "IPC$", Type: ShareTypeNamedPipe})
	if client.Connection.Server.Capabilities&capabilities.CAP_DFS == 0 {
		t.Error("NEGOTIATE response omitted CAP_DFS with IPC$ configured")
	}
	params := dfsReferralParameters(`\server\missing`)
	_, status := sendTrans2WithLimits(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, params, 0, 4096)
	if status != uint32(nt_status.NT_STATUS_ACCESS_DENIED) {
		t.Errorf("referral with no tree returned 0x%08x, want ACCESS_DENIED", status)
	}

	if err := client.TreeConnect("files"); err != nil {
		t.Fatal(err)
	}
	_, status = sendTrans2WithLimits(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, params, 0, 4096)
	if status != uint32(nt_status.NT_STATUS_ACCESS_DENIED) {
		t.Errorf("referral on a disk tree returned 0x%08x, want ACCESS_DENIED", status)
	}
	if err := client.TreeDisconnect(); err != nil {
		t.Fatal(err)
	}
	if err := client.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		parameters []byte
		want       nt_status.NT_STATUS
	}{
		{name: "stand-alone namespace", parameters: params, want: nt_status.NT_STATUS_NOT_FOUND},
		{name: "domain namespace", parameters: dfsReferralParameters(`\lab\missing`), want: nt_status.NT_STATUS_DFS_UNAVAILABLE},
		{name: "domain controller discovery", parameters: dfsReferralParameters(`\LAB`), want: nt_status.NT_STATUS_INVALID_PARAMETER},
		{name: "missing string terminator", parameters: append([]byte{4, 0}, utf16.EncodeUTF16LE(`\server\missing`)...), want: nt_status.NT_STATUS_INVALID_PARAMETER},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, status := sendTrans2WithLimits(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, tc.parameters, 0, 4096)
			if status != uint32(tc.want) {
				t.Errorf("DFS referral returned 0x%08x, want %s", status, tc.want)
			}
		})
	}
	_, _, status = sendTrans2(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, params, []byte{1})
	if status != uint32(nt_status.NT_STATUS_INVALID_PARAMETER) {
		t.Errorf("referral with transaction data returned 0x%08x, want INVALID_PARAMETER", status)
	}

	t.Run("IPC$ tree owned by a different session", func(t *testing.T) {
		owner := client.Session
		other := &smb1client.Session{Client: client, Credentials: owner.Credentials}
		if err := other.SessionSetup(); err != nil {
			t.Fatal(err)
		}
		if other.SessionUID == owner.SessionUID {
			t.Fatal("both sessions received the same UID")
		}
		other.TreeID = owner.TreeID
		client.Session = other
		defer func() { client.Session = owner }()
		_, status := sendTrans2WithLimits(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, params, 0, 4096)
		if status != uint32(nt_status.NT_STATUS_ACCESS_DENIED) {
			t.Errorf("referral on another session's tree returned 0x%08x, want ACCESS_DENIED", status)
		}
	})
}

func TestDFSReferralWithoutIPC(t *testing.T) {
	for _, tc := range []struct {
		name string
		ipc  *Share
	}{
		{name: "missing IPC$"},
		{name: "disk share called IPC$", ipc: &Share{Name: "IPC$", Type: ShareTypeDisk, FS: NewMemoryFileSystem("FILES")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := dfsReferralClient(t, tc.ipc)
			if client.Connection.Server.Capabilities&capabilities.CAP_DFS != 0 {
				t.Error("NEGOTIATE response advertised CAP_DFS without an IPC$ named-pipe share")
			}
			if err := client.TreeConnect("files"); err != nil {
				t.Fatal(err)
			}
			_, status := sendTrans2WithLimits(t, client, subcommands.TRANS2_GET_DFS_REFERRAL, dfsReferralParameters(`\server\missing`), 0, 4096)
			if status != uint32(nt_status.NT_STATUS_NO_SUCH_DEVICE) {
				t.Errorf("DFS referral returned 0x%08x, want NO_SUCH_DEVICE", status)
			}
		})
	}
}

func dfsReferralParameters(path string) []byte {
	return append([]byte{4, 0}, utf16.EncodeUTF16LE(path+"\x00")...)
}
