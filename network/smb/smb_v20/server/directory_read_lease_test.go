package server_test

import (
	"reflect"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDirectoryReadLeases(t *testing.T) {
	tests := []struct {
		name    string
		dialect dialects.Dialect
		local   bool
		enabled bool
		want    bool
	}{
		{"signed SMB 3.1.1", dialects.SMB2_DIALECT_3_1_1, false, true, true},
		{"signed SMB 3.0.2", dialects.SMB2_DIALECT_3_0_2, false, true, true},
		{"SMB 2.1", dialects.SMB2_DIALECT_2_1_0, false, true, false},
		{"unobservable local filesystem", dialects.SMB2_DIALECT_3_1_1, true, true, false},
		{"disabled", dialects.SMB2_DIALECT_3_1_1, false, false, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := server.Config{RequireSigning: true}
			// The same wire test runs against a revision without the option.
			if option := reflect.ValueOf(&config).Elem().FieldByName("EnableDirectoryLeasing"); option.IsValid() {
				option.SetBool(test.enabled)
			}
			memory := smb1.NewMemoryFileSystem("FILES")
			var store smb1.FileSystem = memory
			if test.local {
				local, err := smb1.NewLocalFileSystem(t.TempDir(), "FILES")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := local.Close(); err != nil {
						t.Error(err)
					}
				})
				store = local
			}
			if err := store.Mkdir("dir"); err != nil {
				t.Fatal(err)
			}
			port := serveTestShare(t, config, &server.Share{Name: "files", FS: store})
			holder, err := dial(t, port, test.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			key := [16]byte{0xd1}
			var parent [16]byte
			if test.want {
				parent = [16]byte{0xd0}
			}
			reply := requestDirectoryReadLease(t, holder, "dir", key, parent, 3)
			capability := holder.Connection.Server.Capabilities.Has(capabilities.SMB2_GLOBAL_CAP_DIRECTORY_LEASING)
			if capability != test.want {
				t.Errorf("directory leasing capability = %t, want %t", capability, test.want)
			}
			if !test.want {
				if reply.OplockLevel != commands.SMB2_OPLOCK_LEVEL_NONE {
					t.Fatalf("unsupported directory lease got oplock level %d", reply.OplockLevel)
				}
				return
			}
			assertDirectoryReadLease(t, reply, key, parent, 4)
			assertDirectoryReadLease(t, requestDirectoryReadLease(t, holder, "dir", key, [16]byte{}, 3), key, parent, 4)
			ownChild := commands.NewCreateRequest()
			ownChild.Name, ownChild.ImpersonationLevel = `dir\own.txt`, 2
			ownChild.DesiredAccess, ownChild.ShareAccess = fileflags.GENERIC_WRITE, lockTestShare
			ownChild.CreateDisposition, ownChild.CreateOptions = fileflags.FILE_CREATE, fileflags.FILE_NON_DIRECTORY_FILE
			ownChild.RequestedOplockLevel = commands.SMB2_OPLOCK_LEVEL_LEASE
			ownChild.CreateContexts, err = createcontext.Marshal([]createcontext.CreateContext{
				createcontext.MarshalLeaseV2([16]byte{0xd2}, createcontext.SMB2_LEASE_READ_CACHING, key, 0),
			})
			if err != nil {
				t.Fatal(err)
			}
			replies, err := holder.SendUnrelatedCompound([]*message.Message{holder.NewRequest(ownChild), holder.NewRequest(commands.NewEchoRequest())})
			if err != nil {
				t.Fatal(err)
			}
			child, ok := replies[0].Command.(*commands.CreateResponse)
			if !ok {
				t.Fatalf("same-lease child CREATE returned %+v", replies[0].Command)
			}
			if _, err := holder.WriteFile(child.FileId, 0, []byte("same owner")); err != nil {
				t.Fatal(err)
			}
			assertNoRangeCachingBreak(t, holder)

			writer, err := dial(t, port, test.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.CreateFile(`dir\child.txt`, fileflags.GENERIC_WRITE, lockTestShare, fileflags.FILE_CREATE, fileflags.FILE_NON_DIRECTORY_FILE); err != nil {
				t.Fatal(err)
			}
			assertDirectoryReadLeaseBreak(t, holder, key, 5)
			assertNoRangeCachingBreak(t, holder)

			assertDirectoryReadLease(t, requestDirectoryReadLease(t, holder, "dir", key, [16]byte{}, 5), key, parent, 6)
			if err := memory.AddFile("dir/direct.txt", []byte("out-of-band change")); err != nil {
				t.Fatal(err)
			}
			assertDirectoryReadLeaseBreak(t, holder, key, 7)
			assertDirectoryReadLease(t, requestDirectoryReadLease(t, holder, "dir", key, [16]byte{}, 7), key, parent, 8)
			if err := memory.Rename("dir", "moved", false); err != nil {
				t.Fatal(err)
			}
			assertDirectoryReadLeaseBreak(t, holder, key, 9)
			assertDirectoryReadLease(t, requestDirectoryReadLease(t, holder, "moved", key, [16]byte{}, 9), key, parent, 10)
		})
	}
}

func requestDirectoryReadLease(t *testing.T, c *client.Client, path string, key, parent [16]byte, epoch uint16) *commands.CreateResponse {
	t.Helper()
	raw, err := createcontext.Marshal([]createcontext.CreateContext{
		createcontext.MarshalLeaseV2(key, createcontext.SMB2_LEASE_READ_CACHING, parent, epoch),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name, req.ImpersonationLevel = path, 2
	req.DesiredAccess, req.ShareAccess = fileflags.FILE_READ_DATA, lockTestShare
	req.CreateDisposition, req.CreateOptions = fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE
	req.RequestedOplockLevel, req.CreateContexts = commands.SMB2_OPLOCK_LEVEL_LEASE, raw
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := replies[0].Command.(*commands.CreateResponse)
	if !ok {
		t.Fatalf("directory CREATE returned %+v", replies[0].Command)
	}
	return reply
}

func assertDirectoryReadLease(t *testing.T, reply *commands.CreateResponse, key, parent [16]byte, epoch uint16) {
	t.Helper()
	if reply.OplockLevel != commands.SMB2_OPLOCK_LEVEL_LEASE {
		t.Fatalf("directory CREATE got oplock level %d, want a lease", reply.OplockLevel)
	}
	contexts, err := createcontext.Parse(reply.CreateContexts)
	if err != nil || len(contexts) != 1 || string(contexts[0].Name) != string(createcontext.NameRequestLease) {
		t.Fatalf("directory CREATE got contexts %+v, %v", contexts, err)
	}
	lease, err := createcontext.ParseLeaseV2(contexts[0].Data)
	if err != nil || lease.LeaseKey != key || lease.ParentLeaseKey != parent ||
		lease.LeaseState != createcontext.SMB2_LEASE_READ_CACHING || lease.Epoch != epoch {
		t.Fatalf("directory lease got %+v, %v, want read caching with epoch %d", lease, err, epoch)
	}
}

func assertDirectoryReadLeaseBreak(t *testing.T, c *client.Client, key [16]byte, epoch uint16) {
	t.Helper()
	if !c.Session.SigningActive {
		t.Fatal("expected a signed SMB session")
	}
	c.Transport.SetTimeout(time.Second)
	notification, err := c.WaitBreakNotification()
	if err != nil || notification.LeaseBreak == nil {
		t.Fatalf("directory lease had no break notification: %+v, %v", notification, err)
	}
	change := notification.LeaseBreak
	if change.LeaseKey != key || change.CurrentLeaseState != createcontext.SMB2_LEASE_READ_CACHING ||
		change.NewLeaseState != createcontext.SMB2_LEASE_NONE || change.NewEpoch != epoch || change.Flags != 0 {
		t.Fatalf("directory lease broke incorrectly: %+v", change)
	}
}
