package server_test

import (
	"strings"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func rangeCachingOplock(t *testing.T, c *client.Client, path string, want uint8) types.SMB2_FILEID {
	t.Helper()
	id, level, err := c.CreateFileWithOplock(path, fileflags.FILE_READ_DATA, lockTestShare, fileflags.FILE_OPEN, 0, commands.SMB2_OPLOCK_LEVEL_II)
	if err != nil || level != want {
		t.Fatalf("CREATE %s with level II got level %d, %v, want %d", path, level, err, want)
	}
	return id
}

func rangeCachingLease(t *testing.T, c *client.Client, path string, key [16]byte, epoch uint16, want uint32, wantEpoch uint16) (types.SMB2_FILEID, *createcontext.LeaseV2) {
	t.Helper()
	raw, err := createcontext.Marshal([]createcontext.CreateContext{
		createcontext.MarshalLeaseV2(key, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, epoch),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name, req.ImpersonationLevel = path, 2
	req.DesiredAccess, req.ShareAccess = fileflags.FILE_READ_DATA, lockTestShare
	req.CreateDisposition, req.RequestedOplockLevel = fileflags.FILE_OPEN, commands.SMB2_OPLOCK_LEVEL_LEASE
	req.CreateContexts = raw
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	resp, ok := replies[0].Command.(*commands.CreateResponse)
	if !ok || resp.OplockLevel != commands.SMB2_OPLOCK_LEVEL_LEASE {
		t.Fatalf("CREATE %s with read lease returned %+v", path, replies[0].Command)
	}
	contexts, err := createcontext.Parse(resp.CreateContexts)
	if err != nil || len(contexts) != 1 || string(contexts[0].Name) != string(createcontext.NameRequestLease) {
		t.Fatalf("CREATE %s response contexts %+v, %v", path, contexts, err)
	}
	lease, err := createcontext.ParseLeaseV2(contexts[0].Data)
	if err != nil || lease.LeaseKey != key || lease.LeaseState != want || lease.Epoch != wantEpoch {
		t.Fatalf("CREATE %s with read lease got %+v, %v, want state %d and epoch %d", path, lease, err, want, wantEpoch)
	}
	return resp.FileId, lease
}

func assertRangeOplockBreak(t *testing.T, c *client.Client, id types.SMB2_FILEID) {
	t.Helper()
	c.Transport.SetTimeout(time.Second)
	notification, err := c.WaitBreakNotification()
	if err != nil || notification.OplockBreak == nil || notification.OplockBreak.FileId != id ||
		notification.OplockBreak.NewLevel != commands.SMB2_OPLOCK_LEVEL_NONE {
		t.Fatalf("byte-range lock did not break level II for %v: %+v, %v", id, notification, err)
	}
}

func assertNoRangeCachingBreak(t *testing.T, c *client.Client) {
	t.Helper()
	c.Transport.SetTimeout(100 * time.Millisecond)
	notification, err := c.WaitBreakNotification()
	c.Transport.SetTimeout(time.Second)
	if err == nil || !strings.HasSuffix(err.Error(), ": i/o timeout") {
		t.Fatalf("unexpected caching notification: %+v, %v", notification, err)
	}
}

func TestByteRangeLockBreaksItsOwnLevelII(t *testing.T) {
	fs, a, b := byteRangeTestConnections(t)
	if err := fs.AddFile("unrelated.txt", []byte("other file")); err != nil {
		t.Fatal(err)
	}
	unrelated := rangeCachingOplock(t, b, "unrelated.txt", commands.SMB2_OPLOCK_LEVEL_II)
	owner := rangeCachingOplock(t, a, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
	if err := a.Lock(owner, 5, 1, false, true); err != nil {
		t.Fatal(err)
	}
	assertRangeOplockBreak(t, a, owner)
	assertNoRangeCachingBreak(t, b)
	if err := b.Lock(unrelated, 0, 1, false, true); err != nil {
		t.Fatal(err)
	}
	assertRangeOplockBreak(t, b, unrelated)
}

func TestByteRangeLockBreaksDistinctReadLeaseThroughAlias(t *testing.T) {
	fs, a, b := byteRangeTestConnections(t)
	if err := fs.Link("sample.txt", "alias.txt"); err != nil {
		t.Fatal(err)
	}
	first, _ := rangeCachingLease(t, a, "sample.txt", [16]byte{1}, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	_, other := rangeCachingLease(t, b, "alias.txt", [16]byte{2}, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	if err := a.Lock(first, 9, 2, true, true); err != nil {
		t.Fatal(err)
	}
	b.Transport.SetTimeout(time.Second)
	notification, err := b.WaitBreakNotification()
	if err != nil || notification.LeaseBreak == nil {
		t.Fatalf("locking through the original name did not break the alias lease: %+v, %v", notification, err)
	}
	brk := notification.LeaseBreak
	if brk.LeaseKey != other.LeaseKey || brk.CurrentLeaseState != createcontext.SMB2_LEASE_READ_CACHING ||
		brk.NewLeaseState != createcontext.SMB2_LEASE_NONE || brk.NewEpoch != other.Epoch+1 || brk.AckRequired() {
		t.Fatalf("unexpected lease break %+v", brk)
	}
	assertNoRangeCachingBreak(t, a)
}

func TestByteRangeLockPreservesExistingLeaseOnAnotherOpen(t *testing.T) {
	_, a, b := byteRangeTestConnections(t)
	owner := byteRangeOpen(t, b, "sample.txt", fileflags.FILE_READ_DATA)
	key := [16]byte{4}
	first, _ := rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	if err := a.Lock(first, 9, 2, true, true); err != nil {
		t.Fatal(err)
	}
	rangeCachingLease(t, a, "sample.txt", key, 9, createcontext.SMB2_LEASE_READ_CACHING, 4)
	if err := a.Unlock(first, 9, 2); err != nil {
		t.Fatal(err)
	}
	if err := b.Lock(owner, 10, 1, true, true); err != nil {
		t.Fatal(err)
	}
	a.Transport.SetTimeout(time.Second)
	notification, err := a.WaitBreakNotification()
	if err != nil || notification.LeaseBreak == nil || notification.LeaseBreak.LeaseKey != key || notification.LeaseBreak.NewEpoch != 5 {
		t.Fatalf("reopened lease did not break with its retained epoch: %+v, %v", notification, err)
	}
	assertNoRangeCachingBreak(t, a)
}

func TestByteRangeLockRetainsBrokenLeaseUntilLastOpenCloses(t *testing.T) {
	_, a, b := byteRangeTestConnections(t)
	owner := byteRangeOpen(t, b, "sample.txt", fileflags.FILE_READ_DATA)
	key := [16]byte{5}
	first, _ := rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	if err := b.Lock(owner, 9, 2, true, true); err != nil {
		t.Fatal(err)
	}
	a.Transport.SetTimeout(time.Second)
	notification, err := a.WaitBreakNotification()
	if err != nil || notification.LeaseBreak == nil || notification.LeaseBreak.LeaseKey != key || notification.LeaseBreak.NewEpoch != 5 {
		t.Fatalf("initial lease did not break at epoch 5: %+v, %v", notification, err)
	}
	denied, _ := rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_NONE, 5)
	if err := a.CloseFile(first); err != nil {
		t.Fatal(err)
	}
	if err := b.Unlock(owner, 9, 2); err != nil {
		t.Fatal(err)
	}
	promoted, _ := rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_READ_CACHING, 6)
	if err := a.CloseFile(promoted); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseFile(denied); err != nil {
		t.Fatal(err)
	}
	rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
}

func TestByteRangeLockPreservesLeaseOnReadWriteOpen(t *testing.T) {
	_, a, _ := byteRangeTestConnections(t)
	key := [16]byte{6}
	first, _ := rangeCachingLease(t, a, "sample.txt", key, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	if err := a.Lock(first, 9, 2, true, true); err != nil {
		t.Fatal(err)
	}
	_, lease, err := a.CreateFileWithLease("sample.txt", fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA,
		lockTestShare, fileflags.FILE_OPEN, 0, key, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, 3)
	if err != nil || lease.LeaseKey != key || lease.LeaseState != createcontext.SMB2_LEASE_READ_CACHING || lease.Epoch != 4 {
		t.Fatalf("read-write reopen changed the current lease: %+v, %v", lease, err)
	}
	assertNoRangeCachingBreak(t, a)
}

func TestByteRangeLockUsesAllocationForCaching(t *testing.T) {
	t.Run("inside allocation", func(t *testing.T) {
		fs, a, b := byteRangeTestConnections(t)
		attr, err := fs.Stat("sample.txt")
		if err != nil || attr.AllocationSize <= attr.Size {
			t.Fatalf("fixture needs padding within its allocation: %+v, %v", attr, err)
		}
		owner := byteRangeOpen(t, a, "sample.txt", fileflags.FILE_READ_DATA)
		offset := uint64(attr.AllocationSize - 1)
		if err := a.Lock(owner, offset, 1, true, true); err != nil {
			t.Fatal(err)
		}
		t.Run("level II", func(t *testing.T) {
			id := rangeCachingOplock(t, b, "sample.txt", commands.SMB2_OPLOCK_LEVEL_NONE)
			if err := b.CloseFile(id); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("read lease", func(t *testing.T) {
			id, _ := rangeCachingLease(t, b, "sample.txt", [16]byte{3}, 3, createcontext.SMB2_LEASE_NONE, 3)
			if err := b.CloseFile(id); err != nil {
				t.Fatal(err)
			}
		})
		if err := a.Unlock(owner, offset, 1); err != nil {
			t.Fatal(err)
		}
		rangeCachingOplock(t, b, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
	})
	t.Run("at allocation boundary", func(t *testing.T) {
		fs, a, b := byteRangeTestConnections(t)
		attr, err := fs.Stat("sample.txt")
		if err != nil || attr.AllocationSize <= 0 {
			t.Fatalf("fixture allocation: %+v, %v", attr, err)
		}
		owner := byteRangeOpen(t, a, "sample.txt", fileflags.FILE_READ_DATA)
		id := rangeCachingOplock(t, b, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
		if err := a.Lock(owner, uint64(attr.AllocationSize), 1, true, true); err != nil {
			t.Fatal(err)
		}
		assertNoRangeCachingBreak(t, b)
		if err := b.CloseFile(id); err != nil {
			t.Fatal(err)
		}
		rangeCachingOplock(t, b, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
	})
}

func TestAsynchronousByteRangeGrantBreaksNewLevelII(t *testing.T) {
	fs, a, b := byteRangeTestConnections(t)
	attr, err := fs.Stat("sample.txt")
	if err != nil || attr.AllocationSize <= 0 {
		t.Fatalf("fixture allocation: %+v, %v", attr, err)
	}
	offset := uint64(attr.AllocationSize)
	owner := byteRangeOpen(t, a, "sample.txt", fileflags.FILE_READ_DATA)
	waiter := byteRangeOpen(t, b, "sample.txt", fileflags.FILE_READ_DATA)
	if err := a.Lock(owner, offset, 1, true, true); err != nil {
		t.Fatal(err)
	}
	req := commands.NewLockRequest()
	req.FileId = waiter
	req.Locks = []commands.LockElement{byteRangeElement(offset-1, 2, commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK)}
	msg := b.NewRequest(req)
	b.Transport.SetTimeout(time.Second)
	asyncLockSend(t, b, msg)
	interim := assertLockInterim(t, b, msg)
	cache := rangeCachingOplock(t, a, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
	if err := a.Unlock(owner, offset, 1); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
	assertRangeOplockBreak(t, a, cache)
}

func TestByteRangeLockBreakFollowsCreateResponse(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("LOCKS")
	for _, path := range []string{"slow.txt", "fast.txt"} {
		if err := memory.AddFile(path, []byte("example")); err != nil {
			t.Fatal(err)
		}
	}
	fs := lockIOTestFS{FileSystem: memory, started: make(chan struct{}), release: make(chan struct{})}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: fs})
	t.Cleanup(func() {
		select {
		case <-fs.release:
		default:
			close(fs.release)
		}
	})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	slow := byteRangeOpen(t, a, "slow.txt", fileflags.FILE_READ_DATA)
	actor := byteRangeOpen(t, b, "fast.txt", lockTestAccess)
	create := commands.NewCreateRequest()
	create.Name, create.ImpersonationLevel = "fast.txt", 2
	create.DesiredAccess, create.ShareAccess = fileflags.FILE_READ_DATA, lockTestShare
	create.CreateDisposition, create.RequestedOplockLevel = fileflags.FILE_OPEN, commands.SMB2_OPLOCK_LEVEL_II
	read := commands.NewReadRequest()
	read.FileId, read.Length = slow, 1
	asyncLockSend(t, a, a.NewRequest(create), a.NewRequest(read))
	select {
	case <-fs.started:
	case <-time.After(5 * time.Second):
		t.Fatal("compounded READ did not hold the CREATE reply")
	}
	if err := b.Lock(actor, 0, 1, true, true); err != nil {
		t.Fatal(err)
	}
	// An ordinary write also requests the same break. It reaches the grant
	// in either implementation, including the server before LOCK knew of it.
	if _, err := b.WriteFile(actor, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	assertNoRangeCachingBreak(t, a)
	close(fs.release)
	replies := asyncLockReadFrame(t, a)
	if len(replies) != 2 || replies[0].header.Command != codes.SMB2_CREATE || replies[0].header.Status != 0 ||
		replies[1].header.Command != codes.SMB2_READ || replies[1].header.Status != 0 {
		t.Fatalf("expected CREATE and READ before notification, got %+v", replies)
	}
	var result commands.CreateResponse
	if _, err := result.Unmarshal(replies[0].body); err != nil || result.OplockLevel != commands.SMB2_OPLOCK_LEVEL_II {
		t.Fatalf("CREATE did not publish level II: %+v, %v", result, err)
	}
	assertRangeOplockBreak(t, a, result.FileId)
}
