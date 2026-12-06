package server

import (
	"slices"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// pendingByteRangeLock reserves one connection lock slot while it waits. On
// success the reservation becomes a held range. CANCEL or CLOSE releases it.
type pendingByteRangeLock struct {
	asyncID   uint64
	messageID uint64
	session   *Session
	lock      heldByteRange
	done      chan struct{}
	status    nt_status.NT_STATUS // written under the file mutex before closing done
}

func (p *pendingByteRangeLock) completed() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *pendingByteRangeLock) finish(status nt_status.NT_STATUS) {
	p.status = status
	close(p.done)
}

func (c *Connection) waitForByteRange(r *request, resp *response, open *Open, element commands.LockElement) nt_status.NT_STATUS {
	if !c.adjustLockCount(open, 1) {
		return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
	}
	for id, previous := range c.pendingLocks {
		if previous.completed() {
			delete(c.pendingLocks, id)
		}
	}
	c.nextAsyncID++
	p := &pendingByteRangeLock{
		asyncID: c.nextAsyncID, messageID: r.header.MessageId, session: r.session,
		lock: heldByteRange{
			bytes:     byteRange{offset: element.Offset, length: element.Length},
			exclusive: element.Flags&commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK != 0,
			owner:     open,
		},
		done: make(chan struct{}),
	}
	c.pendingLocks[p.asyncID] = p

	file := open.byteLocks
	file.mutex.Lock()
	file.pending = append(file.pending, p)
	// A release can fall between the initial conflict and queue insertion.
	file.grantPending(c.server.oplocks)
	file.mutex.Unlock()

	interimSent := make(chan struct{})
	resp.asyncID = p.asyncID
	resp.onSent = func([]byte) { close(interimSent) }
	reply := c.asyncReplier(r, p.asyncID)
	go func() {
		select {
		case <-interimSent:
		case <-c.done:
			return
		}
		select {
		case <-p.done:
		case <-c.done:
			return
		}
		select {
		case <-c.done:
			return
		default:
		}
		if p.status.IsSuccess() {
			reply(p.status, commands.NewLockResponse())
		} else {
			reply(p.status, nil)
		}
	}()
	return nt_status.NT_STATUS_PENDING
}

// grantPending tries the file's waiters in order while the file mutex is held.
// Completion signals a waiter without sending on a client transport here.
func (f *fileByteRangeLocks) grantPending(oplocks *oplockTable) {
	f.pending = slices.DeleteFunc(f.pending, func(p *pendingByteRangeLock) bool {
		lock := p.lock
		if conflictsWithByteRange(f.held, lock.owner, lock.bytes, lock.exclusive, true) {
			return false
		}
		// A cache grant may have arrived after the original request started
		// waiting, while the conflicting range was outside allocation.
		oplocks.breakForLock(lock.owner, lock.bytes.offset)
		f.held = append(f.held, lock)
		p.finish(nt_status.NT_STATUS_SUCCESS)
		return true
	})
}

func (c *Connection) cancelByteRangeLock(p *pendingByteRangeLock, status nt_status.NT_STATUS) {
	file := p.lock.owner.byteLocks
	file.mutex.Lock()
	defer file.mutex.Unlock()
	if index := slices.Index(file.pending, p); index >= 0 {
		file.pending = slices.Delete(file.pending, index, index+1)
		c.adjustLockCount(p.lock.owner, -1)
		p.finish(status)
	}
	delete(c.pendingLocks, p.asyncID)
}

func (c *Connection) cancelByteRangeLocks(h *header.Header, session *Session) {
	for id, p := range c.pendingLocks {
		if p.session == session && (h.Flags.IsAsync() && id == h.AsyncId || !h.Flags.IsAsync() && p.messageID == h.MessageId) {
			c.cancelByteRangeLock(p, nt_status.NT_STATUS_CANCELLED)
		}
	}
}

func (c *Connection) closePendingByteRangeLocks(open *Open) {
	if open.session != nil && open.session.shared != nil {
		file := open.byteLocks
		file.mutex.Lock()
		defer file.mutex.Unlock()
		file.pending = slices.DeleteFunc(file.pending, func(p *pendingByteRangeLock) bool {
			if p.lock.owner != open {
				return false
			}
			c.adjustLockCount(open, -1)
			p.finish(nt_status.NT_STATUS_RANGE_NOT_LOCKED)
			return true
		})
		return
	}
	for _, p := range c.pendingLocks {
		if p.lock.owner == open {
			c.cancelByteRangeLock(p, nt_status.NT_STATUS_RANGE_NOT_LOCKED)
		}
	}
}
