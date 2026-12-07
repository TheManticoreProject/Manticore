package server

import (
	"bytes"
	"io"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestAsynchronousLockCancelIsBoundToAuthenticatedSession(t *testing.T) {
	s, err := NewServer(Config{RequireSigning: true})
	if err != nil {
		t.Fatal(err)
	}
	conn := newConnection(s, discardTransport{}, nil)
	conn.dialect = dialects.SMB2_DIALECT_2_1_0
	file := &fileByteRangeLocks{}
	open := &Open{byteLocks: file}
	first := &Session{id: 1, established: true, signingRequired: true, signingKey: bytes.Repeat([]byte{1}, 16)}
	other := &Session{id: 2, established: true, signingRequired: true, signingKey: bytes.Repeat([]byte{2}, 16)}
	conn.sessions[first.id], conn.sessions[other.id] = first, other
	pending := &pendingByteRangeLock{
		asyncID: 1, messageID: 7, session: first, lock: heldByteRange{owner: open}, done: make(chan struct{}),
	}
	file.pending = append(file.pending, pending)
	conn.pendingLocks[pending.asyncID] = pending
	conn.locksHeld = 1

	sendCancel := func(session *Session) {
		t.Helper()
		req := message.NewMessage()
		req.SetCommand(commands.NewCancelRequest())
		req.Header.SessionId = session.id
		req.Header.MessageId = pending.messageID
		req.Header.SetFlags(flags.SMB2_FLAGS_ASYNC_COMMAND)
		req.Header.SetAsyncId(pending.asyncID)
		wire, err := req.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		security.Sign(conn.dialect, conn.signingAlgorithm, session.signingKey, wire)
		if err := conn.handleFrame(wire); err != nil {
			t.Fatal(err)
		}
	}
	sendCancel(other)
	if pending.completed() || conn.locksHeld != 1 || len(file.pending) != 1 {
		t.Fatal("a different authenticated session cancelled the waiting lock")
	}
	sendCancel(first)
	if !pending.completed() || pending.status != nt_status.NT_STATUS_CANCELLED || conn.locksHeld != 0 || len(file.pending) != 0 {
		t.Fatal("the owning session did not cancel its waiting lock")
	}
}

type asyncLockReplyTransport struct {
	discardTransport
	replies chan []byte
	eof     chan struct{}
}

func (t asyncLockReplyTransport) Send(frame []byte) (int, error) {
	t.replies <- bytes.Clone(frame)
	return len(frame), nil
}

func (t asyncLockReplyTransport) SetTimeout(time.Duration) {}

func (t asyncLockReplyTransport) Receive() ([]byte, error) {
	close(t.eof)
	return nil, io.EOF
}

func TestAsynchronousLockCatchesReleaseBeforeQueueAndWaitsForInterim(t *testing.T) {
	s, err := NewServer(Config{})
	if err != nil {
		t.Fatal(err)
	}
	wire := asyncLockReplyTransport{replies: make(chan []byte, 1)}
	holder := newConnection(s, discardTransport{}, nil)
	waiter := newConnection(s, wire, nil)
	t.Cleanup(func() { close(waiter.done) })
	file := &fileByteRangeLocks{}
	first := &Open{byteLocks: file}
	second := &Open{byteLocks: file}
	element := commands.LockElement{Offset: 4, Length: 2, Flags: commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK}
	if status := file.acquire(holder, first, []commands.LockElement{element}); !status.IsSuccess() {
		t.Fatal(status)
	}
	if status := file.acquire(waiter, second, []commands.LockElement{element}); status != nt_status.NT_STATUS_LOCK_NOT_GRANTED {
		t.Fatalf("acquire before release: %s", status)
	}
	unlock := element
	unlock.Flags = commands.SMB2_LOCKFLAG_UNLOCK
	if status := file.unlock(holder, first, []commands.LockElement{unlock}); !status.IsSuccess() {
		t.Fatal(status)
	}

	r := &request{header: header.NewHeader(), session: &Session{id: 1}}
	r.header.Command = codes.SMB2_LOCK
	resp := &response{}
	if status := waiter.waitForByteRange(r, resp, second, element); status != nt_status.NT_STATUS_PENDING {
		t.Fatalf("queue lock: %s", status)
	}
	if p := waiter.pendingLocks[resp.asyncID]; p == nil || !p.completed() {
		t.Fatal("queue missed the release that happened before registration")
	}

	select {
	case <-wire.replies:
		t.Fatal("the final reply overtook the interim response")
	case <-time.After(100 * time.Millisecond):
	}
	resp.onSent(nil)
	select {
	case raw := <-wire.replies:
		h := header.NewHeader()
		if _, err := h.Unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		if h.Command != codes.SMB2_LOCK || h.Status != 0 || !h.Flags.IsAsync() || h.AsyncId != resp.asyncID ||
			!bytes.Equal(raw[header.SMB2_HEADER_SIZE:], []byte{4, 0, 0, 0}) {
			t.Fatalf("final LOCK response = %+v, body %x", h, raw[header.SMB2_HEADER_SIZE:])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the final reply did not follow the interim response")
	}
}

func TestAsynchronousLockTransportShutdownReleasesGrantedWaiter(t *testing.T) {
	s, err := NewServer(Config{})
	if err != nil {
		t.Fatal(err)
	}
	wire := asyncLockReplyTransport{replies: make(chan []byte, 1), eof: make(chan struct{})}
	c := newConnection(s, wire, nil)
	t.Cleanup(func() {
		select {
		case <-c.done:
		default:
			close(c.done)
		}
	})
	memory := smb1.NewMemoryFileSystem("LOCKS")
	if err := memory.AddFile("sample.txt", []byte("example")); err != nil {
		t.Fatal(err)
	}
	file, err := memory.Open("sample.txt", smb1.OpenFlags{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{id: 1}
	share := &Share{Name: "files", FS: memory}
	open := &Open{id: 1, session: session, tree: &Tree{Share: share}, path: "sample.txt", file: file}
	c.opens[open.id] = open
	s.openFiles.add(open, open.path, open.path)
	s.byteLocks.addOpen(open, smb1.FileAttr{})
	req := &request{header: header.NewHeader(), session: session}
	req.header.Command = codes.SMB2_LOCK
	resp := &response{}
	element := commands.LockElement{Offset: 4, Length: 2, Flags: commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK}
	if status := c.waitForByteRange(req, resp, open, element); status != nt_status.NT_STATUS_PENDING {
		t.Fatal(status)
	}
	if p := c.pendingLocks[resp.asyncID]; p == nil || !p.completed() {
		t.Fatal("fixture did not grant the waiting range")
	}
	c.serve()
	select {
	case <-wire.eof:
	default:
		t.Fatal("transport teardown did not exercise EOF")
	}
	select {
	case <-c.done:
	default:
		t.Fatal("transport teardown did not signal the reply worker")
	}
	if c.locksHeld != 0 || len(c.pendingLocks) != 0 || len(open.byteLocks.held) != 0 {
		t.Fatal("transport teardown left a waiting range or reservation")
	}
	resp.onSent(nil)
	select {
	case <-wire.replies:
		t.Fatal("transport teardown let a final reply escape")
	case <-time.After(100 * time.Millisecond):
	}
}
