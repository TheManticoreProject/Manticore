package server_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

type lockWireReply struct {
	header    *header.Header
	body      []byte
	encrypted bool
}

func asyncLockSend(t *testing.T, c *client.Client, requests ...*message.Message) {
	t.Helper()
	wire, err := message.MarshalCompound(requests)
	if err != nil {
		t.Fatal(err)
	}
	for rest := wire; len(rest) != 0; {
		h := header.NewHeader()
		if _, err := h.Unmarshal(rest); err != nil {
			t.Fatal(err)
		}
		length := len(rest)
		if h.NextCommand != 0 {
			length = int(h.NextCommand)
		}
		security.Sign(c.Connection.Dialect, c.Connection.SigningAlgorithmId, c.Session.SigningKey, rest[:length])
		rest = rest[length:]
	}
	if _, err := c.Transport.Send(wire); err != nil {
		t.Fatal(err)
	}
}

func asyncLockReadFrame(t *testing.T, c *client.Client) []lockWireReply {
	t.Helper()
	wire, err := c.Transport.Receive()
	if err != nil {
		t.Fatal(err)
	}
	encrypted := security.IsTransformHeader(wire)
	if encrypted != c.Session.EncryptData {
		t.Fatal("response used the wrong session protection")
	}
	if encrypted {
		wire, err = security.Decrypt(c.Connection.Cipher, c.Session.DecryptionKey, wire)
		if err != nil {
			t.Fatal(err)
		}
	}
	var replies []lockWireReply
	for len(wire) != 0 {
		h := header.NewHeader()
		if _, err := h.Unmarshal(wire); err != nil {
			t.Fatal(err)
		}
		length := len(wire)
		if h.NextCommand != 0 {
			length = int(h.NextCommand)
		}
		if length < header.SMB2_HEADER_SIZE || length > len(wire) {
			t.Fatalf("invalid response segment size %d in %d bytes", length, len(wire))
		}
		if h.Flags.IsSigned() && !security.Verify(c.Connection.Dialect, c.Connection.SigningAlgorithmId, c.Session.SigningKey, wire[:length]) {
			t.Fatalf("invalid signature on %s response", h.Command)
		}
		replies = append(replies, lockWireReply{header: h, body: wire[header.SMB2_HEADER_SIZE:length], encrypted: encrypted})
		wire = wire[length:]
	}
	return replies
}

func asyncLockRequest(c *client.Client, open types.SMB2_FILEID) *message.Message {
	req := commands.NewLockRequest()
	req.FileId = open
	req.Locks = []commands.LockElement{byteRangeElement(20, 2, commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK)}
	return c.NewRequest(req)
}

func assertLockInterim(t *testing.T, c *client.Client, req *message.Message) *header.Header {
	t.Helper()
	replies := asyncLockReadFrame(t, c)
	if len(replies) != 1 {
		t.Fatalf("interim LOCK had %d responses in its frame", len(replies))
	}
	h := replies[0].header
	if h.Command != codes.SMB2_LOCK || h.Status != uint32(nt_status.NT_STATUS_PENDING) ||
		!h.Flags.IsAsync() || h.Flags.IsSigned() || h.AsyncId == 0 || h.Credit == 0 ||
		h.MessageId != req.Header.MessageId || h.SessionId != c.Session.SessionId {
		t.Fatalf("unexpected interim LOCK header: %+v", h)
	}
	if !bytes.Equal(replies[0].body, []byte{9, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("interim LOCK response body %x, want an empty ERROR response", replies[0].body)
	}
	return h
}

func assertLockFinal(t *testing.T, reply lockWireReply, interim *header.Header, want nt_status.NT_STATUS) {
	t.Helper()
	h := reply.header
	if h.Command != codes.SMB2_LOCK || h.Status != uint32(want) || !h.Flags.IsAsync() ||
		h.Flags.IsSigned() == reply.encrypted || h.AsyncId != interim.AsyncId || h.Credit != 0 ||
		h.CreditCharge != interim.CreditCharge || h.MessageId != interim.MessageId || h.SessionId != interim.SessionId {
		t.Fatalf("final LOCK header %+v, want %s and matching async identity", h, want)
	}
	body := []byte{9, 0, 0, 0, 0, 0, 0, 0, 0}
	if want.IsSuccess() {
		body = []byte{4, 0, 0, 0}
	}
	if !bytes.Equal(reply.body, body) {
		t.Fatalf("final LOCK response body %x, want %x", reply.body, body)
	}
}

func asyncLockFixture(t *testing.T, config server.Config) (a, b *client.Client, owner, waiter types.SMB2_FILEID) {
	t.Helper()
	_, port := startServer(t, config)
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err = dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b.Transport.SetTimeout(5 * time.Second)
	owner = byteRangeOpen(t, a, "hello.txt", lockTestAccess)
	waiter = byteRangeOpen(t, b, "hello.txt", lockTestAccess)
	if err := a.Lock(owner, 20, 2, true, true); err != nil {
		t.Fatal(err)
	}
	return a, b, owner, waiter
}

func TestAsynchronousByteRangeLockWaitsWithoutBlockingConnection(t *testing.T) {
	a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true})
	req := asyncLockRequest(b, waiter)
	asyncLockSend(t, b, req)
	interim := assertLockInterim(t, b, req)

	echo := b.NewRequest(commands.NewEchoRequest())
	asyncLockSend(t, b, echo)
	h := asyncLockReadFrame(t, b)[0].header
	if h.Command != codes.SMB2_ECHO || h.MessageId != echo.Header.MessageId || h.Status != 0 || !h.Flags.IsSigned() {
		t.Fatalf("ECHO while LOCK was blocked returned %+v", h)
	}

	if err := a.Unlock(owner, 20, 2); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
	checkByteRangeStatus(t, "waiter owns the granted range", a.Lock(owner, 20, 2, true, true), nt_status.NT_STATUS_LOCK_NOT_GRANTED)
	if err := b.Unlock(waiter, 20, 2); err != nil {
		t.Fatal(err)
	}
}

func TestAsynchronousByteRangeLockCanBeCancelled(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "message ID"
		if async {
			name = "async ID"
		}
		t.Run(name, func(t *testing.T) {
			a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true})
			req := asyncLockRequest(b, waiter)
			asyncLockSend(t, b, req)
			interim := assertLockInterim(t, b, req)
			cancel := message.NewMessage()
			cancel.SetCommand(commands.NewCancelRequest())
			cancel.Header.MessageId = interim.MessageId
			if async {
				cancel.Header.SetFlags(flags.SMB2_FLAGS_ASYNC_COMMAND)
				cancel.Header.SetAsyncId(interim.AsyncId)
			} else {
				cancel.Header.TreeId = b.Session.TreeId
			}

			cancel.Header.SessionId = b.Session.SessionId + 1
			asyncLockSend(t, b, cancel)
			echo := b.NewRequest(commands.NewEchoRequest())
			asyncLockSend(t, b, echo)
			reply := asyncLockReadFrame(t, b)[0].header
			if reply.Command != codes.SMB2_ECHO || reply.MessageId != echo.Header.MessageId {
				t.Fatalf("wrong-session CANCEL completed the lock: %+v", reply)
			}
			cancel.Header.SessionId = b.Session.SessionId
			asyncLockSend(t, b, cancel)
			assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_CANCELLED)
			if err := a.Unlock(owner, 20, 2); err != nil {
				t.Fatal(err)
			}
			checkByteRangeStatus(t, "cancelled waiter did not acquire", a.Lock(owner, 20, 2, true, true), nt_status.NT_STATUS_SUCCESS)
		})
	}
}

func TestAsynchronousByteRangeLockFollowsClose(t *testing.T) {
	t.Run("owner close grants lock", func(t *testing.T) {
		a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true})
		req := asyncLockRequest(b, waiter)
		asyncLockSend(t, b, req)
		interim := assertLockInterim(t, b, req)
		if err := a.CloseFile(owner); err != nil {
			t.Fatal(err)
		}
		assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
	})
	t.Run("waiting open closes", func(t *testing.T) {
		a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true})
		req := asyncLockRequest(b, waiter)
		asyncLockSend(t, b, req)
		interim := assertLockInterim(t, b, req)

		closeReq := commands.NewCloseRequest()
		closeReq.FileId = waiter
		asyncLockSend(t, b, b.NewRequest(closeReq))
		final := make(map[codes.CommandCode]lockWireReply)
		for len(final) < 2 {
			for _, r := range asyncLockReadFrame(t, b) {
				final[r.header.Command] = r
			}
		}
		closeReply := final[codes.SMB2_CLOSE].header
		if closeReply == nil || closeReply.Status != 0 || !closeReply.Flags.IsSigned() {
			t.Fatalf("CLOSE returned %+v", closeReply)
		}
		assertLockFinal(t, final[codes.SMB2_LOCK], interim, nt_status.NT_STATUS_RANGE_NOT_LOCKED)
		if err := a.Unlock(owner, 20, 2); err != nil {
			t.Fatal(err)
		}
		checkByteRangeStatus(t, "closed waiter did not acquire", a.Lock(owner, 20, 2, true, true), nt_status.NT_STATUS_SUCCESS)
	})
}

func TestAsynchronousByteRangeLockInCompound(t *testing.T) {
	a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true})
	req := asyncLockRequest(b, waiter)
	asyncLockSend(t, b, req, b.NewRequest(commands.NewEchoRequest()))
	replies := asyncLockReadFrame(t, b)
	if got := replies[0].header; got.Command != codes.SMB2_LOCK || got.Status != uint32(nt_status.NT_STATUS_INTERNAL_ERROR) || got.Flags.IsAsync() {
		t.Fatalf("nonterminal contended LOCK returned %+v", got)
	}
	if len(replies) == 1 {
		replies = append(replies, asyncLockReadFrame(t, b)...)
	}
	if h := replies[1].header; h.Command != codes.SMB2_ECHO || h.Status != 0 {
		t.Fatalf("unrelated ECHO after failed LOCK returned %+v", h)
	}

	echo := b.NewRequest(commands.NewEchoRequest())
	req = asyncLockRequest(b, waiter)
	asyncLockSend(t, b, echo, req)
	replies = asyncLockReadFrame(t, b)
	if h := replies[0].header; len(replies) != 1 || h.Command != codes.SMB2_ECHO || h.Status != 0 || h.NextCommand != 0 {
		t.Fatalf("terminal compound did not send its prefix separately: %+v", h)
	}
	interim := assertLockInterim(t, b, req)
	if err := a.Unlock(owner, 20, 2); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
}

func TestAsynchronousByteRangeLockOnRelatedOpen(t *testing.T) {
	a, b, owner, _ := asyncLockFixture(t, server.Config{RequireSigning: true})
	open := commands.NewCreateRequest()
	open.Name = "hello.txt"
	open.DesiredAccess = lockTestAccess
	open.ShareAccess = lockTestShare
	open.CreateDisposition = fileflags.FILE_OPEN
	first := b.NewRequest(open)
	req := asyncLockRequest(b, types.SMB2_FILEID{Persistent: ^uint64(0), Volatile: ^uint64(0)})
	req.Header.AddFlags(flags.SMB2_FLAGS_RELATED_OPERATIONS)
	req.Header.SessionId = ^uint64(0)
	req.Header.TreeId = ^uint32(0)
	asyncLockSend(t, b, first, req)
	reply := asyncLockReadFrame(t, b)[0]
	if reply.header.Command != codes.SMB2_CREATE || reply.header.Status != 0 || reply.header.NextCommand != 0 {
		t.Fatalf("related CREATE response: %+v", reply.header)
	}
	created := commands.NewCreateResponse()
	if _, err := created.Unmarshal(reply.body); err != nil {
		t.Fatal(err)
	}
	interim := assertLockInterim(t, b, req)
	if interim.Flags.IsRelatedOperations() {
		t.Fatal("standalone interim response still has the related-operations flag")
	}
	if err := a.Unlock(owner, 20, 2); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
	checkByteRangeStatus(t, "release the range on its related open", b.Unlock(created.FileId, 20, 2), nt_status.NT_STATUS_SUCCESS)
}

func TestAsynchronousByteRangeLockReservesConnectionCapacity(t *testing.T) {
	a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireSigning: true, MaxLocksPerConnection: 1})
	req := asyncLockRequest(b, waiter)
	asyncLockSend(t, b, req)
	first := assertLockInterim(t, b, req)
	asyncLockSend(t, b, asyncLockRequest(b, waiter))
	refused := asyncLockReadFrame(t, b)[0].header
	if refused.Status != uint32(nt_status.NT_STATUS_INSUFFICIENT_RESOURCES) || refused.Flags.IsAsync() {
		t.Fatalf("second waiting lock returned %+v", refused)
	}
	cancel := message.NewMessage()
	cancel.SetCommand(commands.NewCancelRequest())
	cancel.Header.SessionId = b.Session.SessionId
	cancel.Header.MessageId = first.MessageId
	cancel.Header.SetFlags(flags.SMB2_FLAGS_ASYNC_COMMAND)
	cancel.Header.SetAsyncId(first.AsyncId)
	asyncLockSend(t, b, cancel)
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], first, nt_status.NT_STATUS_CANCELLED)

	req = asyncLockRequest(b, waiter)
	asyncLockSend(t, b, req)
	second := assertLockInterim(t, b, req)
	if second.AsyncId == first.AsyncId {
		t.Fatal("reused a pending lock's AsyncId")
	}
	if err := a.Unlock(owner, 20, 2); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], second, nt_status.NT_STATUS_SUCCESS)
	cancel.Header.MessageId = second.MessageId
	cancel.Header.SetAsyncId(second.AsyncId)
	asyncLockSend(t, b, cancel)
	asyncLockSend(t, b, asyncLockRequest(b, waiter))
	refused = asyncLockReadFrame(t, b)[0].header
	if refused.Status != uint32(nt_status.NT_STATUS_INSUFFICIENT_RESOURCES) {
		t.Fatalf("promoted range did not retain its lock slot: %+v", refused)
	}
	if err := b.Unlock(waiter, 20, 2); err != nil {
		t.Fatal(err)
	}
	checkByteRangeStatus(t, "real unlock freed the granted slot", b.Lock(waiter, 20, 2, true, true), nt_status.NT_STATUS_SUCCESS)
}

func TestAsynchronousByteRangeLockUsesSessionEncryption(t *testing.T) {
	a, b, owner, waiter := asyncLockFixture(t, server.Config{RequireEncryption: true})
	req := asyncLockRequest(b, waiter)
	wire, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// Use a nonce distinct from the fixture client's earlier requests.
	wire, err = security.Encrypt(b.Connection.Cipher, b.Session.EncryptionKey, b.Session.SessionId, 1<<62, wire)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Transport.Send(wire); err != nil {
		t.Fatal(err)
	}
	interim := assertLockInterim(t, b, req)
	if err := a.CloseFile(owner); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, b)[0], interim, nt_status.NT_STATUS_SUCCESS)
}
