package server_test

import (
	"errors"
	"fmt"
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

func TestDirectoryLeaseReservation(t *testing.T) {
	fs := smb1.NewMemoryFileSystem("Files")
	p := serveTestShare(t, server.Config{EnableDirectoryLeasing: true, RequireSigning: true}, &server.Share{Name: "files", FS: fs})
	c1, err := dial(t, p, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := dial(t, p, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	if c1.ClientGuid != c2.ClientGuid {
		t.Fatal("lease identity must match across connections")
	}
	for i := range 96 {
		contexts, err := createcontext.Marshal([]createcontext.CreateContext{createcontext.MarshalLeaseV2([16]byte{byte(i + 1)}, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, 0)})
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			name   string
			status uint32
			err    error
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		for j, c := range []*client.Client{c1, c2} {
			name := fmt.Sprintf("d-%d-%d", i, j)
			req := commands.NewCreateRequest()
			req.Name, req.ImpersonationLevel = name, 2
			req.DesiredAccess, req.ShareAccess = fileflags.FILE_LIST_DIRECTORY, lockTestShare
			req.FileAttributes = fileflags.FILE_ATTRIBUTE_DIRECTORY
			req.CreateDisposition, req.CreateOptions = fileflags.FILE_OPEN_IF, fileflags.FILE_DIRECTORY_FILE
			req.RequestedOplockLevel, req.CreateContexts = commands.SMB2_OPLOCK_LEVEL_LEASE, contexts
			go func() {
				<-start
				replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
				if err != nil {
					results <- result{name: name, err: err}
					return
				}
				results <- result{name: name, status: uint32(replies[0].Header.Status)}
			}()
		}
		close(start)
		successes := 0
		for range 2 {
			res := <-results
			if res.err != nil {
				t.Fatal(res.err)
			}
			if nt_status.NT_STATUS(res.status) == nt_status.NT_STATUS_SUCCESS {
				successes++
				continue
			}
			if nt_status.NT_STATUS(res.status) != nt_status.NT_STATUS_INVALID_PARAMETER {
				t.Fatalf("status 0x%x", res.status)
			}
			if _, err := fs.Stat(res.name); !errors.Is(err, smb1.ErrNotFound) {
				t.Fatalf("loser %q changed the backend: %v", res.name, err)
			}
		}
		if successes != 1 {
			t.Fatalf("attempt %d had %d successful same-key opens on distinct directory names", i, successes)
		}
	}
}
