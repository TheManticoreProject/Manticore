package server_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

const (
	lockTestExclusive = commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK | commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY
	lockTestShared    = commands.SMB2_LOCKFLAG_SHARED_LOCK | commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY
	lockTestUnlock    = commands.SMB2_LOCKFLAG_UNLOCK
	lockTestShare     = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	lockTestAccess    = fileflags.FILE_READ_DATA | fileflags.FILE_WRITE_DATA | fileflags.FILE_READ_ATTRIBUTES | fileflags.DELETE
)

func byteRangeElement(offset, length uint64, flags uint32) commands.LockElement {
	return commands.LockElement{Offset: offset, Length: length, Flags: flags}
}

func checkByteRangeStatus(t *testing.T, label string, err error, want nt_status.NT_STATUS) {
	t.Helper()
	if want.IsSuccess() {
		if err != nil {
			t.Errorf("%s: %v", label, err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("0x%08x", uint32(want))) {
		t.Errorf("%s: got %v, want %s", label, err, want)
	}
}

func byteRangeRequest(t *testing.T, c *client.Client, id types.SMB2_FILEID, label string, want nt_status.NT_STATUS, elements ...commands.LockElement) {
	t.Helper()
	req := commands.NewLockRequest()
	req.FileId, req.Locks = id, elements
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	if got := nt_status.NT_STATUS(replies[0].Header.Status); got != want {
		t.Errorf("%s: got %s, want %s", label, got, want)
	}
	if replies[0].Header.Status == 0 {
		if _, ok := replies[0].Command.(*commands.LockResponse); !ok {
			t.Errorf("%s: success has response type %T", label, replies[0].Command)
		}
	}
}

func byteRangeTestConnections(t *testing.T) (*smb1.MemoryFileSystem, *client.Client, *client.Client) {
	t.Helper()
	fs := smb1.NewMemoryFileSystem("LOCKS")
	if err := fs.AddFile("sample.txt", bytes.Repeat([]byte{0x61}, 96)); err != nil {
		t.Fatal(err)
	}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: fs})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	return fs, a, b
}

func byteRangeOpen(t *testing.T, c *client.Client, name string, desired uint32) types.SMB2_FILEID {
	t.Helper()
	id, err := c.CreateFile(name, desired, lockTestShare, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestImmediateByteRangeLocksAndDataAccess(t *testing.T) {
	fs, a, b := byteRangeTestConnections(t)
	first := byteRangeOpen(t, a, "sample.txt", lockTestAccess)
	second := byteRangeOpen(t, b, "sample.txt", lockTestAccess)
	ok := nt_status.NT_STATUS_SUCCESS
	denied := nt_status.NT_STATUS_LOCK_NOT_GRANTED
	conflict := nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	absent := nt_status.NT_STATUS_RANGE_NOT_LOCKED
	checkByteRangeStatus(t, "exclusive acquisition", a.Lock(first, 16, 8, true, true), ok)
	checkByteRangeStatus(t, "overlapping exclusive by same owner", a.Lock(first, 18, 2, true, true), denied)
	checkByteRangeStatus(t, "shared on own exclusive", a.Lock(first, 18, 2, false, true), ok)
	checkByteRangeStatus(t, "exact shared unlock", a.Unlock(first, 18, 2), ok)
	checkByteRangeStatus(t, "other owner denied shared lock", b.Lock(second, 17, 1, false, true), denied)
	checkByteRangeStatus(t, "other owner denied exclusive lock", b.Lock(second, 23, 2, true, true), denied)
	checkByteRangeStatus(t, "adjacent exclusive", b.Lock(second, 24, 4, true, true), ok)
	checkByteRangeStatus(t, "adjacent unlock", b.Unlock(second, 24, 4), ok)
	checkByteRangeStatus(t, "other owner cannot unlock exact range", b.Unlock(second, 16, 8), absent)
	checkByteRangeStatus(t, "owner cannot partially unlock", a.Unlock(first, 16, 4), absent)
	_, err := b.ReadFile(second, 16, 1)
	checkByteRangeStatus(t, "other owner read blocked across exclusive", err, conflict)
	_, err = b.WriteFile(second, 16, []byte{0x62})
	checkByteRangeStatus(t, "other owner write blocked across exclusive", err, conflict)
	_, err = a.ReadFile(first, 16, 1)
	checkByteRangeStatus(t, "exclusive owner read allowed", err, ok)
	_, err = a.WriteFile(first, 16, []byte{0x63})
	checkByteRangeStatus(t, "exclusive owner write allowed", err, ok)
	checkByteRangeStatus(t, "unlock exclusive", a.Unlock(first, 16, 8), ok)

	checkByteRangeStatus(t, "metadata-only open can lock", b.Lock(byteRangeOpen(t, b, "sample.txt", fileflags.FILE_READ_ATTRIBUTES), 1, 1, true, true), ok)
	checkByteRangeStatus(t, "first shared lock", a.Lock(first, 32, 8, false, true), ok)
	checkByteRangeStatus(t, "overlapping shared lock", b.Lock(second, 34, 2, false, true), ok)
	_, err = b.ReadFile(second, 33, 1)
	checkByteRangeStatus(t, "read across a shared lock", err, ok)
	_, err = a.WriteFile(first, 33, []byte{0x64})
	checkByteRangeStatus(t, "shared owner writes blocked", err, conflict)
	_, err = b.WriteFile(second, 33, []byte{0x65})
	checkByteRangeStatus(t, "other owner writes blocked", err, conflict)
	checkByteRangeStatus(t, "zero-length strictly inside shared range", b.Lock(second, 33, 0, true, true), denied)
	checkByteRangeStatus(t, "zero-length at beginning of shared range", b.Lock(second, 32, 0, true, true), ok)
	checkByteRangeStatus(t, "zero-length at end of shared range", b.Lock(second, 40, 0, true, true), ok)
	_, err = a.WriteFile(first, 39, []byte{0x66, 0x67})
	checkByteRangeStatus(t, "write that straddles the shared range", err, conflict)

	checkByteRangeStatus(t, "a lock can extend beyond EOF", a.Lock(first, 100, 8, true, true), ok)
	_, err = b.ReadFile(second, 94, 12)
	checkByteRangeStatus(t, "read crossing EOF checks the whole requested range", err, conflict)
	_, err = b.ReadFile(second, 100, 1)
	checkByteRangeStatus(t, "read conflict takes precedence over EOF", err, conflict)
	data, err := b.ReadFile(second, 94, 5)
	checkByteRangeStatus(t, "short read outside the lock succeeds", err, ok)
	if len(data) != 2 {
		t.Errorf("read to EOF got %d bytes, want 2", len(data))
	}
	_, err = b.WriteFile(second, 100, []byte{0x68})
	checkByteRangeStatus(t, "write extension still conflicts", err, conflict)
	emptyWrite := commands.NewWriteRequest()
	emptyWrite.FileId, emptyWrite.Offset = second, 112
	replies, err := b.SendUnrelatedCompound([]*message.Message{b.NewRequest(emptyWrite), b.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	if response, ok := replies[0].Command.(*commands.WriteResponse); !ok || response.Count != 0 {
		t.Errorf("empty write response = %v, want zero-byte success", replies[0].Command)
	}
	stat, err := fs.Stat("sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	if stat.Size != 96 {
		t.Errorf("empty write grew file to %d bytes, want 96", stat.Size)
	}

	checkByteRangeStatus(t, "close releases the first open's locks", a.CloseFile(first), ok)
	checkByteRangeStatus(t, "the second open still has a shared lock", b.Lock(second, 34, 1, true, true), denied)
	checkByteRangeStatus(t, "unlock second open's shared range", b.Unlock(second, 34, 2), ok)
	checkByteRangeStatus(t, "closed exclusive released", b.Lock(second, 100, 8, true, true), ok)
	checkByteRangeStatus(t, "stale file identifier", a.Lock(first, 16, 1, true, true), nt_status.NT_STATUS_FILE_CLOSED)
}

func TestImmediateByteRangeLockArraysAndLimits(t *testing.T) {
	_, a, b := byteRangeTestConnections(t)
	first := byteRangeOpen(t, a, "sample.txt", lockTestAccess)
	second := byteRangeOpen(t, b, "sample.txt", lockTestAccess)
	ok := nt_status.NT_STATUS_SUCCESS
	bad := nt_status.NT_STATUS_INVALID_PARAMETER
	denied := nt_status.NT_STATUS_LOCK_NOT_GRANTED
	absent := nt_status.NT_STATUS_RANGE_NOT_LOCKED
	byteRangeRequest(t, a, first, "empty request", bad)
	byteRangeRequest(t, a, first, "unknown flag", bad, byteRangeElement(48, 1, lockTestExclusive|0x80))
	byteRangeRequest(t, a, first, "invalid acquisition array", bad, byteRangeElement(48, 1, lockTestExclusive), byteRangeElement(49, 1, lockTestUnlock))
	checkByteRangeStatus(t, "malformed acquisition makes no changes", a.Unlock(first, 48, 1), absent)
	byteRangeRequest(t, a, first, "non-immediate in multi-entry acquisition", bad,
		byteRangeElement(48, 1, lockTestExclusive), byteRangeElement(49, 1, commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK))
	checkByteRangeStatus(t, "exclusive on first open", a.Lock(first, 16, 8, true, true), ok)
	byteRangeRequest(t, b, second, "conflict rolls back acquisitions", denied,
		byteRangeElement(0, 4, lockTestExclusive), byteRangeElement(17, 1, lockTestExclusive))
	checkByteRangeStatus(t, "rolled-back range available to another open", a.Lock(first, 0, 4, true, true), ok)
	byteRangeRequest(t, a, first, "prefix unlock survives later missing range", absent,
		byteRangeElement(0, 4, lockTestUnlock), byteRangeElement(60, 2, lockTestUnlock))
	checkByteRangeStatus(t, "first range was unlocked", b.Lock(second, 0, 4, true, true), ok)
	byteRangeRequest(t, b, second, "unlock with immediate bit", bad,
		byteRangeElement(0, 4, lockTestUnlock|commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY))
	checkByteRangeStatus(t, "invalid unlock leaves lock intact", a.Lock(first, 0, 4, true, true), denied)
	byteRangeRequest(t, b, second, "prefix unlock survives later invalid flags", bad,
		byteRangeElement(0, 4, lockTestUnlock), byteRangeElement(60, 2, lockTestExclusive))
	checkByteRangeStatus(t, "malformed release preserved the successful unlock", b.Unlock(second, 0, 4), absent)

	checkByteRangeStatus(t, "one byte at max offset", b.Lock(second, ^uint64(0), 1, true, true), ok)
	checkByteRangeStatus(t, "one byte at max offset conflicts", a.Lock(first, ^uint64(0), 1, true, true), denied)
	_, err := a.ReadFile(first, ^uint64(0), 1)
	checkByteRangeStatus(t, "invalid signed read offset takes precedence over a lock", err, bad)
	_, err = a.WriteFile(first, ^uint64(0), []byte{0x61})
	checkByteRangeStatus(t, "invalid signed write offset takes precedence over a lock", err, bad)
	checkByteRangeStatus(t, "reject a wrapping range", a.Lock(first, ^uint64(0), 2, true, true), nt_status.NT_STATUS_INVALID_LOCK_RANGE)
	byteRangeRequest(t, a, first, "wrapping range after a valid range", nt_status.NT_STATUS_INVALID_LOCK_RANGE,
		byteRangeElement(83, 1, lockTestExclusive), byteRangeElement(^uint64(0), 2, lockTestExclusive))
	checkByteRangeStatus(t, "invalid acquisition range leaves no prefix lock", a.Unlock(first, 83, 1), absent)
	checkByteRangeStatus(t, "release the max-endpoint range", b.Unlock(second, ^uint64(0), 1), ok)
	checkByteRangeStatus(t, "uncontended lock can complete without FAIL_IMMEDIATELY", b.Lock(second, 45, 1, true, false), ok)
	checkByteRangeStatus(t, "release uncontended range", b.Unlock(second, 45, 1), ok)

	large := make([]commands.LockElement, smb1.DefaultMaxLocksPerConnection+1)
	for i := range large {
		large[i] = byteRangeElement(uint64(100+2*i), 1, lockTestExclusive)
	}
	byteRangeRequest(t, a, first, "bounded lock count", nt_status.NT_STATUS_INSUFFICIENT_RESOURCES, large...)
	checkByteRangeStatus(t, "resource refusal leaves no locks", b.Lock(second, 100, 1, true, true), ok)
	checkByteRangeStatus(t, "release the competing range", b.Unlock(second, 100, 1), ok)
	checkByteRangeStatus(t, "finish the earlier exclusive range", a.Unlock(first, 16, 8), ok)
	half := smb1.DefaultMaxLocksPerConnection / 2
	byteRangeRequest(t, a, first, "fill half the connection's limit", ok, large[:half]...)
	byteRangeRequest(t, a, first, "fill the rest of the connection's limit", ok, large[half:2*half]...)
	checkByteRangeStatus(t, "limit includes previous acquisitions", a.Lock(first, large[2*half].Offset, 1, true, true), nt_status.NT_STATUS_INSUFFICIENT_RESOURCES)
	checkByteRangeStatus(t, "release one slot", a.Unlock(first, large[0].Offset, 1), ok)
	checkByteRangeStatus(t, "released slot is reusable", a.Lock(first, large[2*half].Offset, 1, true, true), ok)
	checkByteRangeStatus(t, "close releases the connection's lock slots", a.CloseFile(first), ok)
	reopened := byteRangeOpen(t, a, "sample.txt", lockTestAccess)
	checkByteRangeStatus(t, "acquire on new open", a.Lock(reopened, 100, 1, true, true), ok)
	checkByteRangeStatus(t, "foreign open cannot be used", b.Lock(reopened, 110, 1, true, true), nt_status.NT_STATUS_FILE_CLOSED)

	root, err := b.CreateFile("", fileflags.FILE_READ_ATTRIBUTES, lockTestShare, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	checkByteRangeStatus(t, "directory cannot be locked", b.Lock(root, 0, 1, true, true), bad)
	if err := b.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}
	pipe := byteRangeOpen(t, b, "srvsvc", fileflags.GENERIC_READ|fileflags.GENERIC_WRITE)
	checkByteRangeStatus(t, "named pipe cannot be locked", b.Lock(pipe, 0, 1, true, true), nt_status.NT_STATUS_INVALID_DEVICE_REQUEST)
}

func TestImmediateByteRangeLocksFollowFileIdentity(t *testing.T) {
	fs, a, b := byteRangeTestConnections(t)
	if err := fs.Link("sample.txt", "alias.txt"); err != nil {
		t.Fatal(err)
	}
	first := byteRangeOpen(t, a, "sample.txt", lockTestAccess)
	alias := byteRangeOpen(t, b, "alias.txt", lockTestAccess)
	ok := nt_status.NT_STATUS_SUCCESS
	conflict := nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	checkByteRangeStatus(t, "exclusive on original name", a.Lock(first, 8, 4, true, true), ok)
	_, err := b.ReadFile(alias, 8, 1)
	checkByteRangeStatus(t, "hard-link open observes the lock", err, conflict)
	if err := a.RenameByHandle(first, "renamed.txt", false); err != nil {
		t.Fatal(err)
	}
	newOpen := byteRangeOpen(t, b, "renamed.txt", lockTestAccess)
	_, err = b.WriteFile(newOpen, 10, []byte{0x69})
	checkByteRangeStatus(t, "renamed file retains the lock", err, conflict)
	if err := fs.AddFile("sample.txt", []byte("different file")); err != nil {
		t.Fatal(err)
	}
	newObject := byteRangeOpen(t, b, "sample.txt", lockTestAccess)
	_, err = b.ReadFile(newObject, 8, 1)
	checkByteRangeStatus(t, "old name resolves to a new unlocked object", err, ok)
	checkByteRangeStatus(t, "close original open releases lock", a.CloseFile(first), ok)
	_, err = b.ReadFile(alias, 8, 1)
	checkByteRangeStatus(t, "alias can read after release", err, ok)
}

type lockPathFS struct{ smb1.FileSystem }

type lockPathFile struct{ smb1.File }

func (fs lockPathFS) Open(path string, flags smb1.OpenFlags) (smb1.File, error) {
	file, err := fs.FileSystem.Open(path, flags)
	if err != nil {
		return nil, err
	}
	return lockPathFile{File: file}, nil
}

func (file lockPathFile) Stat() (smb1.FileAttr, error) {
	attr, err := file.File.Stat()
	attr.FileID, attr.VolumeID = 0, 0
	return attr, err
}

func TestImmediateByteRangeLocksFollowFallbackPath(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FALLBACK")
	if err := memory.AddFile("sample.txt", []byte("before rename")); err != nil {
		t.Fatal(err)
	}
	if err := memory.AddFile("SAMPLE.txt", []byte("distinct file")); err != nil {
		t.Fatal(err)
	}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: lockPathFS{FileSystem: memory}})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	first := byteRangeOpen(t, a, "sample.txt", lockTestAccess)
	original := byteRangeOpen(t, b, "sample.txt", lockTestAccess)
	ok := nt_status.NT_STATUS_SUCCESS
	conflict := nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	checkByteRangeStatus(t, "lock using the path fallback", a.Lock(first, 2, 4, true, true), ok)
	_, err = b.ReadFile(original, 2, 1)
	checkByteRangeStatus(t, "existing opens share the fallback key", err, conflict)
	otherCase := byteRangeOpen(t, b, "SAMPLE.txt", lockTestAccess)
	_, err = b.ReadFile(otherCase, 2, 1)
	checkByteRangeStatus(t, "case-sensitive names identify distinct fallback files", err, ok)
	if err := a.RenameByHandle(first, "shifted.txt", false); err != nil {
		t.Fatal(err)
	}
	newOpen := byteRangeOpen(t, b, "shifted.txt", lockTestAccess)
	_, err = b.ReadFile(newOpen, 2, 1)
	checkByteRangeStatus(t, "new open uses the renamed fallback key", err, conflict)
	checkByteRangeStatus(t, "release lock after rename", a.Unlock(first, 2, 4), ok)
	_, err = b.ReadFile(original, 2, 1)
	checkByteRangeStatus(t, "existing open reads after unlock", err, ok)
}

type lockIOTestFS struct {
	smb1.FileSystem
	started, release chan struct{}
}

func (fs lockIOTestFS) Open(path string, flags smb1.OpenFlags) (smb1.File, error) {
	file, err := fs.FileSystem.Open(path, flags)
	if err != nil || path != "slow.txt" {
		return file, err
	}
	return lockIOTestFile{File: file, started: fs.started, release: fs.release}, nil
}

type lockIOTestFile struct {
	smb1.File
	started, release chan struct{}
}

func (file lockIOTestFile) ReadAt(buf []byte, offset int64) (int, error) {
	close(file.started)
	<-file.release
	return file.File.ReadAt(buf, offset)
}

func TestImmediateByteRangeLockIsIndependentOfOtherFiles(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("LOCKS")
	for _, path := range []string{"slow.txt", "fast.txt"} {
		if err := memory.AddFile(path, []byte("example")); err != nil {
			t.Fatal(err)
		}
	}
	fs := lockIOTestFS{FileSystem: memory, started: make(chan struct{}), release: make(chan struct{})}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: fs})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	slow := byteRangeOpen(t, a, "slow.txt", lockTestAccess)
	fast := byteRangeOpen(t, b, "fast.txt", lockTestAccess)
	readDone := make(chan error, 1)
	go func() {
		_, err := a.ReadFile(slow, 0, 1)
		readDone <- err
	}()
	defer func() {
		close(fs.release)
		if err := <-readDone; err != nil {
			t.Errorf("slow read failed: %v", err)
		}
	}()
	select {
	case <-fs.started:
	case <-time.After(5 * time.Second):
		t.Fatal("read did not reach the backend")
	}
	lockDone := make(chan error, 1)
	go func() { lockDone <- b.Lock(fast, 0, 1, true, true) }()
	select {
	case err := <-lockDone:
		checkByteRangeStatus(t, "lock on unrelated file", err, nt_status.NT_STATUS_SUCCESS)
	case <-time.After(time.Second):
		t.Error("lock on fast.txt waited for an unrelated backend read")
	}
}
