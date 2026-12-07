package server_test

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestCreateMaximalAccessContext(t *testing.T) {
	fs, port := startServer(t, server.Config{RequireSigning: true})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	first, contexts := createMaxAccessFile(t, c, commands.SMB2_OPLOCK_LEVEL_NONE)
	if len(contexts) != 0 {
		t.Fatalf("unsolicited create contexts: %#v", contexts)
	}
	maximum := createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess}
	tests := []struct {
		name      string
		request   createcontext.CreateContext
		status    nt_status.NT_STATUS
		access    uint32
		wantLease bool
	}{
		{"empty timestamp with lease", maximum, nt_status.NT_STATUS_SUCCESS, 0x001f01ff, true},
		{"same timestamp", createcontext.CreateContext{
			Name: maximum.Name, Data: binary.LittleEndian.AppendUint64(nil, first.ChangeTime),
		}, nt_status.NT_STATUS_NONE_MAPPED, 0, false},
		{"different timestamp", createcontext.CreateContext{
			Name: maximum.Name, Data: binary.LittleEndian.AppendUint64(nil, first.ChangeTime+1),
		}, nt_status.NT_STATUS_SUCCESS, 0x001f01ff, false},
		{"unusable timestamp", createcontext.CreateContext{
			Name: maximum.Name, Data: []byte{1},
		}, nt_status.NT_STATUS_SUCCESS, 0x001f01ff, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requests := []createcontext.CreateContext{test.request}
			oplock := uint8(commands.SMB2_OPLOCK_LEVEL_NONE)
			if test.wantLease {
				oplock = commands.SMB2_OPLOCK_LEVEL_LEASE
				requests = append(requests, createcontext.MarshalLeaseV2(
					[16]byte{1}, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, 0))
			}
			reply, contexts := createMaxAccessFile(t, c, oplock, requests...)
			assertMaxAccess(t, contexts, test.status, test.access)
			if test.wantLease {
				if reply.OplockLevel != commands.SMB2_OPLOCK_LEVEL_LEASE || len(contexts) != 2 {
					t.Fatalf("CREATE lost its lease: oplock %d, contexts %#v", reply.OplockLevel, contexts)
				}
				for _, ctx := range contexts {
					if string(ctx.Name) == "RqLs" {
						if _, err := createcontext.ParseLeaseResponse(ctx.Data); err != nil {
							t.Fatal(err)
						}
						return
					}
				}
				t.Fatal("lease response context not found")
			}
		})
	}

	t.Run("read-only object", func(t *testing.T) {
		if err := fs.SetAttr("hello.txt", smb1.FileAttr{ReadOnly: true}, smb1.AttrMask{ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
		_, contexts := createMaxAccessFile(t, c, commands.SMB2_OPLOCK_LEVEL_NONE, maximum)
		assertMaxAccess(t, contexts, nt_status.NT_STATUS_SUCCESS, 0x001f01f9)
	})
}

func TestCreateMaximalAccessContextReadOnlyPolicies(t *testing.T) {
	for _, backendReadOnly := range []bool{false, true} {
		name := "share policy"
		if backendReadOnly {
			name = "backend policy"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			fs, err := newLocalFS(t, root, "FILES")
			if err != nil {
				t.Fatal(err)
			}
			fs.SetReadOnly(backendReadOnly)
			c := startMaximalAccessShare(t, fs, !backendReadOnly)
			tree := c.Connection.TreeConnectTable[c.Session.TreeId]
			if tree.MaximalAccess != 0x001200a9 {
				t.Fatalf("read-only TREE_CONNECT access = %#08x, want 0x001200a9", tree.MaximalAccess)
			}
			_, contexts := createMaxAccessFile(t, c, commands.SMB2_OPLOCK_LEVEL_NONE,
				createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess})
			assertMaxAccess(t, contexts, nt_status.NT_STATUS_SUCCESS, 0x001200a9)
		})
	}
}

func TestCreateMaximalAccessUsesOpenedFile(t *testing.T) {
	fs := smb1.NewMemoryFileSystem("FILES")
	if err := fs.AddFile("hello.txt", []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetAttr("hello.txt", smb1.FileAttr{ReadOnly: true}, smb1.AttrMask{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	c := startMaximalAccessShare(t, replaceOnOpenFileSystem{fs}, false)
	reply, contexts := createMaxAccessFile(t, c, commands.SMB2_OPLOCK_LEVEL_NONE,
		createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess})
	assertMaxAccess(t, contexts, nt_status.NT_STATUS_SUCCESS, 0x001f01f9)
	if reply.EndOfFile != 3 {
		t.Fatalf("CREATE reported the replacement file size %d, want the opened file size 3", reply.EndOfFile)
	}
}

type replaceOnOpenFileSystem struct{ *smb1.MemoryFileSystem }

func (fs replaceOnOpenFileSystem) Open(path string, flags smb1.OpenFlags) (smb1.File, error) {
	file, err := fs.MemoryFileSystem.Open(path, flags)
	if err != nil {
		return nil, err
	}
	if err := fs.Rename(path, "old.txt", false); err != nil {
		file.Close()
		return nil, err
	}
	if err := fs.AddFile(path, []byte("writable replacement")); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func startMaximalAccessShare(t *testing.T, fs smb1.FileSystem, readOnly bool) *client.Client {
	t.Helper()
	config := server.Config{RequireSigning: true}
	srv, err := server.NewServer(withTestIdentity(&config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	if err := srv.AddShare(&server.Share{Name: "files", FS: fs, ReadOnly: readOnly}); err != nil {
		t.Fatal(err)
	}
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	c, err := dial(t, listener.Addr().(*net.TCPAddr).Port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func createMaxAccessFile(t *testing.T, c *client.Client, oplock uint8, contexts ...createcontext.CreateContext) (*commands.CreateResponse, []createcontext.CreateContext) {
	t.Helper()
	raw, err := createcontext.Marshal(contexts)
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name = "hello.txt"
	req.ImpersonationLevel = 2
	req.DesiredAccess = fileflags.FILE_READ_ATTRIBUTES
	req.ShareAccess = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	req.CreateDisposition = fileflags.FILE_OPEN
	req.RequestedOplockLevel = oplock
	req.CreateContexts = raw
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := replies[0].Command.(*commands.CreateResponse)
	if !ok {
		t.Fatalf("CREATE response: %T, status %#x", replies[0].Command, replies[0].Header.Status)
	}
	if err := c.CloseFile(reply.FileId); err != nil {
		t.Fatal(err)
	}
	parsed, err := createcontext.Parse(reply.CreateContexts)
	if err != nil {
		t.Fatal(err)
	}
	return reply, parsed
}

func assertMaxAccess(t *testing.T, contexts []createcontext.CreateContext, status nt_status.NT_STATUS, access uint32) {
	t.Helper()
	for _, ctx := range contexts {
		if string(ctx.Name) != "MxAc" {
			continue
		}
		if len(ctx.Data) != 8 {
			t.Fatalf("MxAc response length %d, want 8", len(ctx.Data))
		}
		gotStatus := binary.LittleEndian.Uint32(ctx.Data)
		gotAccess := binary.LittleEndian.Uint32(ctx.Data[4:])
		if gotStatus != uint32(status) || gotAccess != access {
			t.Fatalf("MxAc status/access %#x/%#x, want %#x/%#x", gotStatus, gotAccess, uint32(status), access)
		}
		return
	}
	t.Fatalf("MxAc response context missing from %#v", contexts)
}
