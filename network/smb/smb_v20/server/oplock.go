package server

import (
	"bytes"
	"sync"

	"github.com/TheManticoreProject/Manticore/logger"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// Only level II oplocks and read leases are granted: they let a client cache
// reads, so withdrawing one needs no acknowledgement and never stalls the change
// that caused it. Write and handle caching would have to park that change until
// the client flushed and acknowledged.

// oplockTable holds open files' oplocks and leases across connections. A lease
// keeps its state and epoch as long as it has an open, even after a break.
type oplockTable struct {
	mutex      sync.Mutex
	grants     map[*fileByteRangeLocks]map[*Open]*oplockGrant
	leaseOpens map[leaseIdentity]int
}

// oplockGrant associates an open with a level II oplock or a read lease.
type oplockGrant struct {
	conn    *Connection
	session *Session
	fileID  types.SMB2_FILEID
	lease   *readLease
	v2      bool
	visible chan struct{}
}

type leaseIdentity struct {
	client [16]byte
	key    [16]byte
}

// Opens with the same lease share a record. State and epoch are protected by
// the oplock table mutex. The identity is immutable.
type readLease struct {
	identity leaseIdentity
	state    uint32
	epoch    uint16
}

func newOplockTable() *oplockTable {
	return &oplockTable{
		grants:     make(map[*fileByteRangeLocks]map[*Open]*oplockGrant),
		leaseOpens: make(map[leaseIdentity]int),
	}
}

// grant answers a CREATE's oplock or lease request, returning the level and the
// create contexts that carry it.
func (t *oplockTable) grant(c *Connection, open *Open, requestedLevel uint8, requestContexts []createcontext.CreateContext, resp *response, writeOpen bool) (uint8, []createcontext.CreateContext) {
	var lease leaseRequest
	var identity *leaseIdentity
	if requestedLevel == commands.SMB2_OPLOCK_LEVEL_LEASE {
		var valid bool
		lease, valid = requestedLease(c.dialect, requestContexts)
		if valid && !open.isDir {
			identity = &leaseIdentity{client: c.clientGUID, key: lease.LeaseKey}
		}
	}
	if writeOpen {
		// The new open does not have a record yet. Use its requested key
		// to avoid breaking an existing lease belonging to the same client.
		t.breakGrants(open, false, identity)
	}
	if open.isDir || requestedLevel == commands.SMB2_OPLOCK_LEVEL_NONE {
		return commands.SMB2_OPLOCK_LEVEL_NONE, nil
	}
	file := open.byteLocks
	file.mutex.Lock()
	defer file.mutex.Unlock()
	blocked := file.locksIntersectAllocation(open)

	t.mutex.Lock()
	defer t.mutex.Unlock()
	grants := t.grants[file]

	g := &oplockGrant{conn: c, session: open.session, fileID: open.fileID()}
	level := uint8(commands.SMB2_OPLOCK_LEVEL_II)
	var contexts []createcontext.CreateContext
	if requestedLevel == commands.SMB2_OPLOCK_LEVEL_LEASE {
		if identity == nil {
			return commands.SMB2_OPLOCK_LEVEL_NONE, nil
		}
		g.v2 = lease.v2
		for _, current := range grants {
			if current.lease != nil && current.lease.identity == *identity {
				g.lease = current.lease
				break
			}
		}
		if g.lease == nil {
			g.lease = &readLease{identity: *identity, epoch: lease.Epoch}
		}
		// A second open uses the existing state and epoch. Only promoting
		// a lease from NONE to READ advances its epoch here.
		if !blocked && g.lease.state == createcontext.SMB2_LEASE_NONE {
			g.lease.state = createcontext.SMB2_LEASE_READ_CACHING
			g.lease.epoch++
		}
		answer := createcontext.MarshalLeaseV1(lease.LeaseKey, g.lease.state)
		if lease.v2 {
			answer = createcontext.MarshalLeaseV2(lease.LeaseKey, g.lease.state, lease.ParentLeaseKey, g.lease.epoch)
		}
		contexts = []createcontext.CreateContext{answer}
		level = commands.SMB2_OPLOCK_LEVEL_LEASE
	} else if blocked {
		return commands.SMB2_OPLOCK_LEVEL_NONE, nil
	}

	if grants == nil {
		grants = make(map[*Open]*oplockGrant)
		t.grants[file] = grants
	}
	if g.lease != nil {
		t.leaseOpens[g.lease.identity]++
	}
	g.visible = make(chan struct{})
	resp.onSent = func([]byte) { close(g.visible) }
	grants[open] = g
	return level, contexts
}

// leaseRequest is a lease request asking for read caching.
type leaseRequest struct {
	createcontext.LeaseV2
	v2 bool
}

// requestedLease finds a lease request asking for read caching. Leases need 2.1,
// and the version 2 form needs 3.x.
func requestedLease(dialect dialects.Dialect, contexts []createcontext.CreateContext) (leaseRequest, bool) {
	if dialectRank[dialect] < dialectRank[dialects.SMB2_DIALECT_2_1_0] {
		return leaseRequest{}, false
	}
	for _, ctx := range contexts {
		if !bytes.Equal(ctx.Name, createcontext.NameRequestLease) {
			continue
		}
		var lease leaseRequest
		if v2, err := createcontext.ParseLeaseV2(ctx.Data); err == nil && security.IsSMB3(dialect) {
			lease = leaseRequest{LeaseV2: *v2, v2: true}
		} else if v1, err := createcontext.ParseLeaseV1(ctx.Data); err == nil {
			lease.LeaseKey, lease.LeaseState = v1.LeaseKey, v1.LeaseState
		} else {
			return leaseRequest{}, false
		}
		return lease, lease.LeaseState&createcontext.SMB2_LEASE_READ_CACHING != 0
	}
	return leaseRequest{}, false
}

// breakOthers withdraws every grant on the file except those of the acting
// open and of the lease it belongs to, notifying their holders.
func (t *oplockTable) breakOthers(actor *Open) {
	t.breakGrants(actor, false, nil)
}

// breakForLock applies the lock-control rules of MS-FSA 2.1.5.8 and 2.1.4.12.
// The file mutex prevents a new grant between this check and lock acquisition.
func (t *oplockTable) breakForLock(actor *Open, offset uint64) {
	t.mutex.Lock()
	hasGrants := len(t.grants[actor.byteLocks]) != 0
	t.mutex.Unlock()
	if hasGrants {
		attr, err := actor.file.Stat()
		if err != nil || attr.AllocationSize < 0 || offset < uint64(attr.AllocationSize) {
			t.breakGrants(actor, true, nil)
		}
	}
}

func (t *oplockTable) breakGrants(actor *Open, lockControl bool, requestedLease *leaseIdentity) {
	type notification struct {
		grant *oplockGrant
		epoch uint16
	}
	var broken []notification
	leases := make(map[*readLease]*oplockGrant)
	t.mutex.Lock()
	key := actor.byteLocks
	own := t.grants[key][actor]
	for open, g := range t.grants[key] {
		if g.lease != nil {
			if g.lease.state == createcontext.SMB2_LEASE_NONE || (own != nil && own.lease == g.lease) ||
				(requestedLease != nil && g.lease.identity == *requestedLease) {
				continue
			}
			if leases[g.lease] == nil || g.isVisible() {
				leases[g.lease] = g
			}
			continue
		}
		if open == actor && !lockControl {
			continue
		}
		delete(t.grants[key], open)
		broken = append(broken, notification{grant: g})
	}
	for lease, g := range leases {
		lease.state = createcontext.SMB2_LEASE_NONE
		lease.epoch++
		broken = append(broken, notification{grant: g, epoch: lease.epoch})
	}
	if len(t.grants[key]) == 0 {
		delete(t.grants, key)
	}
	t.mutex.Unlock()

	for _, b := range broken {
		// Sent apart, so a client not reading its socket cannot stall the actor.
		go b.grant.notify(b.epoch)
	}
}

func (g *oplockGrant) isVisible() bool {
	select {
	case <-g.visible:
		return true
	default:
		return false
	}
}

// release forgets an open's grant.
func (t *oplockTable) release(open *Open) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	key := open.byteLocks
	if g := t.grants[key][open]; g != nil && g.lease != nil {
		identity := g.lease.identity
		if t.leaseOpens[identity] == 1 {
			delete(t.leaseOpens, identity)
		} else {
			t.leaseOpens[identity]--
		}
	}
	delete(t.grants[key], open)
	if len(t.grants[key]) == 0 {
		delete(t.grants, key)
	}
}

// acknowledgeBreak validates the open or lease according to MS-SMB2 3.3.5.22.
// Level II and read-only breaks complete as soon as the server initiates them,
// so there is no outstanding break to acknowledge.
func (c *Connection) acknowledgeBreak(r *request, _ *response) nt_status.NT_STATUS {
	switch ack := r.command.(type) {
	case *commands.OplockBreakRequest:
		legacyLeaseSize := c.dialect == dialects.SMB2_DIALECT_2_0_2 && ack.StructureSize == commands.LeaseBreakAckStructureSize
		if ack.StructureSize != commands.OplockBreakRequestStructureSize && !legacyLeaseSize {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
		open := c.lookupOpen(r, ack.FileId)
		if open == nil {
			return nt_status.NT_STATUS_FILE_CLOSED
		}
		r.fileID = open.fileID()
		return nt_status.NT_STATUS_INVALID_DEVICE_STATE
	case *commands.LeaseBreakAckRequest:
		table := c.server.oplocks
		table.mutex.Lock()
		known := table.leaseOpens[leaseIdentity{client: c.clientGUID, key: ack.LeaseKey}] != 0
		table.mutex.Unlock()
		if !known {
			return nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND
		}
		return nt_status.NT_STATUS_UNSUCCESSFUL
	default:
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
}

// notify sends the server-initiated break: an oplock or lease falls to none.
func (g *oplockGrant) notify(epoch uint16) {
	// The holder needs the CREATE response before it can process this break.
	select {
	case <-g.visible:
	case <-g.conn.done:
		return
	}
	var body command_interface.CommandInterface
	if g.lease != nil {
		notification := commands.NewLeaseBreakNotification()
		notification.LeaseKey = g.lease.identity.key
		notification.CurrentLeaseState = createcontext.SMB2_LEASE_READ_CACHING
		notification.NewLeaseState = createcontext.SMB2_LEASE_NONE
		if g.v2 {
			notification.NewEpoch = epoch
		}
		body = notification
	} else {
		notification := commands.NewOplockBreakRequest()
		notification.OplockLevel = commands.SMB2_OPLOCK_LEVEL_NONE
		notification.FileId = g.fileID
		body = notification
	}

	// An unsolicited message carries MessageId 0xFFFFFFFFFFFFFFFF and no
	// session, and is not signed; it is encrypted when the holder's session is.
	m := message.NewMessage()
	m.Header.MessageId = ^uint64(0)
	m.Header.Flags = flags.SMB2_FLAGS_SERVER_TO_REDIR
	m.SetCommand(body)
	frame, err := m.Marshal()
	if err == nil && g.session.encryptData {
		frame, err = security.Encrypt(g.conn.cipher, g.session.encryptionKey, g.session.id, g.session.nonce.Add(1), frame)
	}
	if err == nil {
		err = g.conn.send(frame)
	}
	if err != nil {
		logger.Debugf("SMB2 server: failed to send a break to %s: %v", g.conn.remote, err)
	}
}
