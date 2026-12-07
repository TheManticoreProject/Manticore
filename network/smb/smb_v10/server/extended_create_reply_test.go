package server

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"

	smb1client "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestNtCreateReturnsRequestedExtendedWireReply(t *testing.T) {
	fs := NewMemoryFileSystem("FILES")
	for _, name := range []string{"writable.txt", "readonly.txt"} {
		if err := fs.AddFile(name, []byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	if err := fs.SetAttr("readonly.txt", FileAttr{ReadOnly: true}, AttrMask{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "writable.txt"), []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	local, err := NewLocalFileSystem(root, "BACKEND")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := local.Close(); err != nil {
			t.Error(err)
		}
	})
	local.SetReadOnly(true)
	config := conformanceConfig(SigningDisabled)
	config.AllowGuest = true
	srv, transport := pipedServer(t, config)
	for _, share := range []*Share{
		{Name: "FILES", Type: ShareTypeDisk, FS: fs},
		{Name: "READONLY", Type: ShareTypeDisk, FS: fs, ReadOnly: true},
		{Name: "BACKEND", Type: ShareTypeDisk, FS: local},
		{Name: "IPC$", Type: ShareTypeNamedPipe, Pipes: newEchoPipe("testpipe")},
	} {
		if err := srv.AddShare(share); err != nil {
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

	for _, tc := range []struct {
		name      string
		share     string
		path      string
		flags     types.ULONG
		wantWords byte
		wantLen   int
		wantState uint16
		wantMax   uint32
	}{
		{"ordinary disk", "FILES", `\writable.txt`, 0, 34, 71, 0, 0},
		{"extended writable", "FILES", `\writable.txt`, 0x10, 42, 103, 7, 0x001f01ff},
		{"extended read-only file", "FILES", `\readonly.txt`, 0x10, 42, 103, 7, 0x001200a9},
		{"extended read-only share", "READONLY", `\writable.txt`, 0x10, 42, 103, 7, 0x001200a9},
		{"extended read-only backend", "BACKEND", `\writable.txt`, 0x10, 42, 103, 7, 0x001200a9},
		{"ordinary pipe", "IPC$", `\testpipe`, 0, 34, 71, pipeStateMessageMode, 0},
		{"extended pipe", "IPC$", `\testpipe`, 0x10, 42, 103, pipeStateMessageMode, 0x0012019b},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := client.TreeConnect(tc.share); err != nil {
				t.Fatal(err)
			}
			if tc.share == "BACKEND" {
				tree := client.Connection.TreeConnectTable[client.Session.TreeID].(*commands.TreeConnectAndxResponse)
				if got := uint32(tree.MaximalShareAccessRights); got != tc.wantMax {
					t.Errorf("backend's maximal tree access = %#08x, want %#08x", got, tc.wantMax)
				}
			}
			t.Cleanup(func() {
				if err := client.TreeDisconnect(); err != nil {
					t.Error(err)
				}
			})
			req := commands.NewNtCreateAndxRequest()
			req.Flags = tc.flags
			req.DesiredAccess = types.ULONG(fileflags.GENERIC_READ)
			req.ShareAccess = types.ULONG(fileflags.FILE_SHARE_READ)
			req.CreateDisposition = types.ULONG(fileflags.FILE_OPEN)
			req.CreateOptions = types.ULONG(fileflags.FILE_NON_DIRECTORY_FILE)
			req.ImpersonationLevel = 2
			pathRequest(t, &req.FileName, tc.path)
			req.NameLength = types.USHORT(len(req.FileName.Buffer))

			status, body := sendLegacy(t, client, codes.SMB_COM_NT_CREATE_ANDX, req)
			if status != 0 {
				t.Fatalf("NT_CREATE_ANDX status = %#08x", status)
			}
			if len(body) == 0 || body[0] != tc.wantWords || len(body) != tc.wantLen {
				t.Fatalf("wire reply = %x (%d bytes), want WordCount %d and %d bytes", body, len(body), tc.wantWords, tc.wantLen)
			}
			if got := binary.LittleEndian.Uint16(body[66:68]); got != tc.wantState {
				t.Errorf("file or pipe wire state = %#04x, want %#04x", got, tc.wantState)
			}
			if tc.wantWords == 42 {
				if got := binary.LittleEndian.Uint32(body[93:97]); got != tc.wantMax {
					t.Errorf("maximal access = %#08x, want %#08x", got, tc.wantMax)
				}
				if got := binary.LittleEndian.Uint32(body[97:101]); got != tc.wantMax {
					t.Errorf("guest maximal access = %#08x, want %#08x", got, tc.wantMax)
				}
			}
			response := commands.NewNtCreateAndxResponse()
			if _, err := response.Unmarshal(body); err != nil {
				t.Fatal(err)
			}
			if err := client.CloseFile(smb1client.FID(response.FID)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
