package server_test

import (
	"errors"
	"testing"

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

func TestDirectoryLeaseContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  uint32
		status nt_status.NT_STATUS
	}{
		{"colliding key", createcontext.SMB2_LEASE_READ_CACHING, nt_status.NT_STATUS_INVALID_PARAMETER},
		{"colliding key on new path", createcontext.SMB2_LEASE_READ_CACHING, nt_status.NT_STATUS_INVALID_PARAMETER},
		{"strip write", createcontext.SMB2_LEASE_READ_CACHING | createcontext.SMB2_LEASE_HANDLE_CACHING | createcontext.SMB2_LEASE_WRITE_CACHING, nt_status.NT_STATUS_SUCCESS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := smb1.NewMemoryFileSystem("Files")
			for _, d := range []string{"a", "b"} {
				if err := fs.Mkdir(d); err != nil {
					t.Fatal(err)
				}
			}
			p := serveTestShare(t, server.Config{EnableDirectoryLeasing: true, RequireSigning: true}, &server.Share{Name: "files", FS: fs})
			c, err := dial(t, p, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			key := [16]byte{2}
			if tc.status != nt_status.NT_STATUS_SUCCESS {
				assertDirectoryReadLease(t, requestDirectoryReadLease(t, c, "a", key, [16]byte{}, 0), key, [16]byte{}, 1)
			}
			contexts, err := createcontext.Marshal([]createcontext.CreateContext{createcontext.MarshalLeaseV2(key, tc.state, [16]byte{}, 0)})
			if err != nil {
				t.Fatal(err)
			}
			req := commands.NewCreateRequest()
			req.Name, req.ImpersonationLevel = "b", 2
			req.DesiredAccess, req.ShareAccess = fileflags.FILE_LIST_DIRECTORY, lockTestShare
			req.FileAttributes = fileflags.FILE_ATTRIBUTE_DIRECTORY
			req.CreateDisposition, req.CreateOptions = fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE
			if tc.name == "colliding key on new path" {
				req.Name, req.CreateDisposition = "new", fileflags.FILE_OPEN_IF
			}
			req.RequestedOplockLevel, req.CreateContexts = commands.SMB2_OPLOCK_LEVEL_LEASE, contexts
			replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
			if err != nil {
				t.Fatal(err)
			}
			if nt_status.NT_STATUS(replies[0].Header.Status) != tc.status {
				t.Fatalf("status %v, want %v", replies[0].Header.Status, tc.status)
			}
			if req.Name == "new" {
				if _, err := fs.Stat("new"); !errors.Is(err, smb1.ErrNotFound) {
					t.Fatalf("rejected CREATE changed the filesystem: %v", err)
				}
			}
			if tc.status == nt_status.NT_STATUS_SUCCESS {
				reply, ok := replies[0].Command.(*commands.CreateResponse)
				if !ok {
					t.Fatalf("directory CREATE returned %#v", replies[0].Command)
				}
				assertDirectoryReadLease(t, reply, key, [16]byte{}, 1)
			}
		})
	}
}
func TestDirectoryLeaseServerScope(t *testing.T) {
	fs := smb1.NewMemoryFileSystem("Files")
	if err := fs.Mkdir("dir"); err != nil {
		t.Fatal(err)
	}
	clients := make([]*client.Client, 0, 2)
	key := [16]byte{0xd1}
	for _, id := range []byte{1, 2} {
		p := serveTestShare(t, server.Config{EnableDirectoryLeasing: true, RequireSigning: true, ServerGUID: [16]byte{id}}, &server.Share{Name: "files", FS: fs})
		c, err := dial(t, p, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
		assertDirectoryReadLease(t, requestDirectoryReadLease(t, c, "dir", key, [16]byte{}, 0), key, [16]byte{}, 1)
	}
	a, b := clients[0], clients[1]
	if a.ClientGuid != b.ClientGuid {
		t.Fatal("the test must use the same machine identity on both servers")
	}
	contexts, err := createcontext.Marshal([]createcontext.CreateContext{createcontext.MarshalLeaseV2([16]byte{0xd2}, createcontext.SMB2_LEASE_READ_CACHING, key, 0)})
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name, req.ImpersonationLevel = `dir\new`, 2
	req.DesiredAccess, req.ShareAccess = fileflags.GENERIC_WRITE, lockTestShare
	req.CreateDisposition, req.CreateOptions = fileflags.FILE_CREATE, fileflags.FILE_NON_DIRECTORY_FILE
	req.RequestedOplockLevel, req.CreateContexts = commands.SMB2_OPLOCK_LEVEL_LEASE, contexts
	responses, err := a.SendUnrelatedCompound([]*message.Message{a.NewRequest(req), a.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	if responses[0].Header.Status != 0 {
		t.Fatalf("child creation status: %v", responses[0].Header.Status)
	}
	assertNoRangeCachingBreak(t, a)
	assertDirectoryReadLeaseBreak(t, b, key, 2)
}
