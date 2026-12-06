package server_test

import (
	"bytes"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestNetBIOSSessionNegotiatesAndEnforcesSingleCreditIO(t *testing.T) {
	const singleCredit = 1 << 16
	const maxRead = 2 * singleCredit
	const maxWrite = 3 * singleCredit
	payload := bytes.Repeat([]byte{0x61}, singleCredit+1)
	for _, tc := range []struct {
		name        string
		listen      func() (transport.Listener, error)
		newClient   func(net.IP, int) *client.Client
		read, write uint32
		large       bool
		aboveSingle nt_status.NT_STATUS
	}{
		{"NetBIOS Session Service", func() (transport.Listener, error) { return transport.ListenNBT("127.0.0.1:0", nil) },
			client.NewClientUsingNBTTransport, singleCredit, singleCredit, false, nt_status.NT_STATUS_INVALID_PARAMETER},
		{"Direct TCP", func() (transport.Listener, error) { return transport.ListenTCP("127.0.0.1:0") },
			client.NewClientUsingTCPTransport, maxRead, maxWrite, true, nt_status.NT_STATUS_SUCCESS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := server.Config{RequireSigning: true, MaxReadSize: maxRead, MaxWriteSize: maxWrite,
				Pipes: maximalAccessTestHandler{session: maximalAccessTestPipe{}}}
			withTestIdentity(&config)
			srv, err := server.NewServer(config)
			if err != nil {
				t.Fatal(err)
			}
			store := smb1.NewMemoryFileSystem("FILES")
			if err := store.AddFile("sample.bin", payload); err != nil {
				t.Fatal(err)
			}
			if err := srv.AddShare(&server.Share{Name: "files", FS: store}); err != nil {
				t.Fatal(err)
			}
			listener, err := tc.listen()
			if err != nil {
				t.Fatal(err)
			}
			go srv.Serve(listener)
			t.Cleanup(func() { srv.Close() })
			port := listener.Addr().(*net.TCPAddr).Port
			ip := net.IPv4(127, 0, 0, 1)
			c := tc.newClient(ip, port)
			c.Profile = c.Profile.Clone()
			c.Profile.Dialects = []dialects.Dialect{dialects.SMB2_DIALECT_2_1_0}
			if err := c.Connect(ip, port); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Disconnect() })
			neg := c.Connection.Server
			wantCaps := capabilities.SMB2_GLOBAL_CAP_DFS | capabilities.SMB2_GLOBAL_CAP_LEASING
			if tc.large {
				wantCaps |= capabilities.SMB2_GLOBAL_CAP_LARGE_MTU
			}
			if neg.Capabilities != wantCaps || neg.MaxReadSize != tc.read || neg.MaxWriteSize != tc.write || neg.MaxTransactSize != max(tc.read, tc.write) {
				t.Errorf("NEGOTIATE = caps %#x, read %d, write %d, transaction %d", neg.Capabilities, neg.MaxReadSize, neg.MaxWriteSize, neg.MaxTransactSize)
			}
			creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := c.SessionSetup(creds); err != nil {
				t.Fatal(err)
			}
			check := func(label string, cmd command_interface.CommandInterface, want nt_status.NT_STATUS) {
				t.Helper()
				out, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(cmd), c.NewRequest(commands.NewEchoRequest())})
				if err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				if got := nt_status.NT_STATUS(out[0].Header.Status); got != want {
					t.Errorf("%s = %s, want %s", label, got, want)
				}
				if out[1].Header.Status != 0 {
					t.Errorf("%s: ECHO failed", label)
				}
			}
			for _, handle := range []struct{ share, name string }{{"files", "sample.bin"}, {"IPC$", "srvsvc"}} {
				if err := c.TreeConnect(handle.share); err != nil {
					t.Fatal(err)
				}
				id := byteRangeOpen(t, c, handle.name, fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA)
				read := commands.NewReadRequest()
				read.FileId, read.Length = id, singleCredit
				check(handle.share+" READ 64 KiB", read, nt_status.NT_STATUS_SUCCESS)
				read.Length++
				check(handle.share+" READ beyond 64 KiB", read, tc.aboveSingle)
				write := commands.NewWriteRequest()
				write.FileId, write.Data = id, payload[:singleCredit]
				check(handle.share+" WRITE 64 KiB", write, nt_status.NT_STATUS_SUCCESS)
				write.Data = payload
				check(handle.share+" WRITE beyond 64 KiB", write, tc.aboveSingle)
				if err := c.CloseFile(id); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
