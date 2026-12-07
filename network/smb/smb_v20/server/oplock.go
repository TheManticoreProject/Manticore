package server

import (
	"bytes"
	"sync"

	"github.com/TheManticoreProject/Manticore/logger"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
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
	mutex               sync.Mutex
	grants              map[oplockFile]map[*Open]*oplockGrant
	leaseOpens          map[leaseIdentity]int
	directoryLeaseKeys  map[leaseIdentity]oplockFile
	pendingLeaseCreates map[leaseIdentity]chan struct{}
}

type directoryLeaseFile struct {
	store *smb1.MemoryFileSystem
	id    uint64
}

type oplockFile struct {
	ranges    *fileByteRangeLocks
	directory directoryLeaseFile
}

func (o *Open) oplockFile() oplockFile {
	if o.directoryLease.store != nil {
		return oplockFile{directory: o.directoryLease}
	}
	return oplockFile{ranges: o.byteLocks}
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
	parent   [16]byte
	state    uint32
	epoch    uint16
}

func newOplockTable() *oplockTable {
	return &oplockTable{
		grants:              make(map[oplockFile]map[*Open]*oplockGrant),
		leaseOpens:          make(map[leaseIdentity]int),
		directoryLeaseKeys:  make(map[leaseIdentity]oplockFile),
		pendingLeaseCreates: make(map[leaseIdentity]chan struct{}),
	}
}

// reserveLeaseCreate keeps the name check and the grant in one transaction
// for a lease identity, without holding the table lock during backend I/O.
func (t *oplockTable) reserveLeaseCreate(identity leaseIdentity) func() {
	for {
		t.mutex.Lock()
		if pending := t.pendingLeaseCreates[identity]; pending != nil {
			t.mutex.Unlock()
			<-pending
			continue
		}
		done := make(chan struct{})
		t.pendingLeaseCreates[identity] = done
		t.mutex.Unlock()
		return func() {
			t.mutex.Lock()
			delete(t.pendingLeaseCreates, identity)
			close(done)
			t.mutex.Unlock()
		}
	}
}

func (t *oplockTable) leaseDirectory(identity leaseIdentity) (directoryLeaseFile, bool) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.directoryLeaseKeys[identity].directory, t.leaseOpens[identity] != 0
}

// grant answers a CREATE's oplock or lease request, returning the level and the
// create contexts that carry it.
func (t *oplockTable) grant(c *Connection, open *Open, requestedLevel uint8, requestContexts []createcontext.CreateContext, resp *response, writeOpen bool) (uint8, []createcontext.CreateContext) {
	var lease leaseRequest
	var identity *leaseIdentity
	if requestedLevel == commands.SMB2_OPLOCK_LEVEL_LEASE {
		var valid bool
		lease, valid = requestedLease(c.dialect, requestContexts)
		directoryAllowed := open.directoryLease.store != nil && lease.v2
		if valid && lease.LeaseState&createcontext.SMB2_LEASE_READ_CACHING != 0 && (!open.isDir || directoryAllowed) {
			identity = &leaseIdentity{client: c.clientGUID, key: lease.LeaseKey}
		}
	}
	if writeOpen {
		// The new open does not have a record yet. Use its requested key
		// to avoid breaking an existing lease belonging to the same client.
		t.breakGrants(open, false, identity)
	}
	if (open.isDir && identity == nil) || requestedLevel == commands.SMB2_OPLOCK_LEVEL_NONE {
		return commands.SMB2_OPLOCK_LEVEL_NONE, nil
	}
	file := open.oplockFile()
	blocked := false
	if file.ranges != nil {
		file.ranges.mutex.Lock()
		defer file.ranges.mutex.Unlock()
		blocked = file.ranges.locksIntersectAllocation(open)
	}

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
		if directory, exists := t.directoryLeaseKeys[*identity]; exists && directory != file {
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
			if open.isDir && t.leaseOpens[*identity] != 0 {
				return commands.SMB2_OPLOCK_LEVEL_NONE, nil
			}
			g.lease = &readLease{identity: *identity, epoch: lease.Epoch}
			if open.isDir && lease.LeaseFlags&createcontext.SMB2_LEASE_FLAG_PARENT_LEASE_KEY_SET != 0 {
				g.lease.parent = lease.ParentLeaseKey
			}
		}
		// A second open uses the existing state and epoch. Only promoting
		// a lease from NONE to READ advances its epoch here.
		if !blocked && g.lease.state == createcontext.SMB2_LEASE_NONE {
			g.lease.state = createcontext.SMB2_LEASE_READ_CACHING
			g.lease.epoch++
		}
		answer := createcontext.MarshalLeaseV1(lease.LeaseKey, g.lease.state)
		if lease.v2 {
			parent := lease.ParentLeaseKey
			if open.isDir {
				parent = g.lease.parent
			}
			answer = createcontext.MarshalLeaseV2(lease.LeaseKey, g.lease.state, parent, g.lease.epoch)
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
		if open.isDir {
			t.directoryLeaseKeys[g.lease.identity] = file
		}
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
		return lease, true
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
	hasGrants := len(t.grants[actor.oplockFile()]) != 0
	t.mutex.Unlock()
	if hasGrants {
		attr, err := actor.file.Stat()
		if err != nil || attr.AllocationSize < 0 || offset < uint64(attr.AllocationSize) {
			t.breakGrants(actor, true, nil)
		}
	}
}

func (t *oplockTable) breakGrants(actor *Open, lockControl bool, requestedLease *leaseIdentity) {
	t.mutex.Lock()
	broken := t.collectBreaks(actor.oplockFile(), actor, lockControl, requestedLease)
	t.mutex.Unlock()
	sendOplockBreaks(broken)
}

func (t *oplockTable) breakDirectory(directory directoryLeaseFile, owner smb1.DirectoryLeaseOwner) {
	var parent *leaseIdentity
	if owner.Key != ([16]byte{}) {
		parent = &leaseIdentity{client: owner.ClientGUID, key: owner.Key}
	}
	t.mutex.Lock()
	broken := t.collectBreaks(oplockFile{directory: directory}, nil, false, parent)
	t.mutex.Unlock()
	sendOplockBreaks(broken)
}

type oplockBreak struct {
	grants []*oplockGrant
	epoch  uint16
}

// collectBreaks updates state under the table lock before notifications go out.
func (t *oplockTable) collectBreaks(key oplockFile, actor *Open, lockControl bool, requestedLease *leaseIdentity) []oplockBreak {
	var broken []oplockBreak
	leases := make(map[*readLease][]*oplockGrant)
	own := t.grants[key][actor]
	for open, g := range t.grants[key] {
		if g.lease != nil {
			if g.lease.state == createcontext.SMB2_LEASE_NONE || (own != nil && own.lease == g.lease) ||
				(requestedLease != nil && g.lease.identity == *requestedLease) {
				continue
			}
			leases[g.lease] = append(leases[g.lease], g)
			continue
		}
		if open == actor && !lockControl {
			continue
		}
		delete(t.grants[key], open)
		broken = append(broken, oplockBreak{grants: []*oplockGrant{g}})
	}
	for lease, grants := range leases {
		lease.state = createcontext.SMB2_LEASE_NONE
		lease.epoch++
		broken = append(broken, oplockBreak{grants: grants, epoch: lease.epoch})
	}
	if len(t.grants[key]) == 0 {
		delete(t.grants, key)
	}
	return broken
}

func sendOplockBreaks(broken []oplockBreak) {
	for _, b := range broken {
		// Sent apart, so a client not reading its socket cannot stall the actor.
		go b.send()
	}
}

func (b oplockBreak) send() {
	if len(b.grants) == 1 {
		b.grants[0].notify(b.epoch)
		return
	}
	// Prefer opens whose CREATE response is already on the wire. Retry a
	// failed send through another granted connection (MS-SMB2 3.3.4.7).
	attempted := make(map[*Connection]struct{})
	var pending []*oplockGrant
	for _, grant := range b.grants {
		if !grant.isVisible() {
			pending = append(pending, grant)
			continue
		}
		if _, seen := attempted[grant.conn]; seen {
			continue
		}
		attempted[grant.conn] = struct{}{}
		if grant.notify(b.epoch) {
			return
		}
	}
	waiting := pending[:0]
	for _, grant := range pending {
		if _, seen := attempted[grant.conn]; seen {
			continue
		}
		attempted[grant.conn] = struct{}{}
		waiting = append(waiting, grant)
	}
	if len(waiting) == 1 {
		waiting[0].notify(b.epoch)
		return
	}

	// Each connection sends its CREATE responses in order. Wait for the
	// first eligible connection rather than parking on one pending response.
	ready := make(chan *oplockGrant, len(waiting))
	stop := make(chan struct{})
	defer close(stop)
	for _, grant := range waiting {
		go func() {
			select {
			case <-grant.visible:
				ready <- grant
			case <-grant.conn.done:
				if grant.isVisible() {
					ready <- grant
				} else {
					ready <- nil
				}
			case <-stop:
			}
		}()
	}
	for range waiting {
		if grant := <-ready; grant != nil && grant.notify(b.epoch) {
			return
		}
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
	key := open.oplockFile()
	if g := t.grants[key][open]; g != nil && g.lease != nil {
		identity := g.lease.identity
		if t.leaseOpens[identity] == 1 {
			delete(t.leaseOpens, identity)
			delete(t.directoryLeaseKeys, identity)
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
func (g *oplockGrant) notify(epoch uint16) bool {
	// The holder needs the CREATE response before it can process this break.
	select {
	case <-g.visible:
	case <-g.conn.done:
		if !g.isVisible() {
			return false
		}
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
	if err != nil {
		return false
	}
	if g.sendNotification(g.conn, frame) {
		return true
	}
	if shared := g.session.shared; shared != nil {
		shared.mutex.Lock()
		alternates := make([]*Connection, 0, len(shared.channels))
		for conn := range shared.channels {
			if conn != g.conn {
				alternates = append(alternates, conn)
			}
		}
		shared.mutex.Unlock()
		for _, conn := range alternates {
			if g.sendNotification(conn, frame) {
				return true
			}
		}
	}
	return false
}

func (g *oplockGrant) sendNotification(conn *Connection, frame []byte) bool {
	select {
	case <-conn.done:
		return false
	default:
	}
	var err error
	if g.session.encryptData {
		frame, err = security.Encrypt(conn.cipher, g.session.encryptionKey, g.session.id, g.session.nonce.Add(1), frame)
	}
	if err == nil {
		err = conn.send(frame)
	}
	if err != nil {
		logger.Debugf("SMB2 server: failed to send a break to %s: %v", conn.remote, err)
	}
	return err == nil
}
