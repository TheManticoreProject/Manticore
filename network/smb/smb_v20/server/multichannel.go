package server

import (
	"strings"
	"sync"
	"sync/atomic"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

const maxSessionChannels = 32

// multichannelSession owns the state shared by a signed-in user's connections.
// A connection holds the mutex while dispatching an operation on this session.
type multichannelSession struct {
	mutex  sync.Mutex
	closed atomic.Bool

	dialect          dialects.Dialect
	clientGUID       [16]byte
	cipher           uint16
	signingAlgorithm int

	channels   map[*Connection]struct{}
	opens      map[uint64]*Open
	budget     channelBudget
	nextTreeID uint32
}

const (
	openBudget = iota
	lockBudget
)

// channelBudgetMutex protects these counts and changes to channel membership.
// Each attached connection accounts for every open and lock it can use.
type channelBudget [2]int

type pendingChannelBinding struct {
	session *multichannelSession
	auth    Session
}

func (c *Connection) hasSessionSlot() bool {
	for id, session := range c.sessions {
		if session.shared != nil && session.shared.closed.Load() {
			delete(c.sessions, id)
			delete(c.channelSigningKeys, id)
		}
	}
	for id, binding := range c.pendingBindings {
		if binding.session.closed.Load() {
			delete(c.pendingBindings, id)
		}
	}
	return len(c.sessions)+len(c.pendingBindings) < c.server.config.MaxSessionsPerConnection
}

func (c *Connection) registerMultichannelSession(session *Session) bool {
	if !c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) || len(session.signingKey) == 0 {
		return true
	}
	s := c.server
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.multichannelSessions[session.id] != nil {
		return false
	}
	session.shared = &multichannelSession{
		dialect: c.dialect, clientGUID: c.clientGUID, cipher: c.cipher, signingAlgorithm: c.signingAlgorithm,
		channels: map[*Connection]struct{}{c: {}},
		opens:    make(map[uint64]*Open),
	}
	s.multichannelSessions[session.id] = session
	return true
}

// unregisterMultichannelSession runs while the caller owns the session mutex.
func (c *Connection) unregisterMultichannelSession(session *Session) {
	session.shared.closed.Store(true)
	c.server.channelBudgetMutex.Lock()
	clear(session.shared.channels)
	c.server.channelBudgetMutex.Unlock()
	c.server.mutex.Lock()
	delete(c.server.multichannelSessions, session.id)
	c.server.mutex.Unlock()
}

func (c *Connection) bindChannel(r *request, resp *response, req *commands.SessionSetupRequest) nt_status.NT_STATUS {
	if !c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) {
		return nt_status.NT_STATUS_REQUEST_NOT_ACCEPTED
	}
	h := r.header
	id := h.SessionId
	if id == 0 || req.PreviousSessionId != 0 || req.Flags != commands.SMB2_SESSION_FLAG_BINDING ||
		r.encrypted || !h.Flags.IsSigned() || h.Flags.IsRelatedOperations() || h.NextCommand != 0 {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if existing := c.sessions[id]; existing != nil {
		if existing.shared != nil && existing.shared.closed.Load() {
			return nt_status.NT_STATUS_USER_SESSION_DELETED
		}
		return nt_status.NT_STATUS_REQUEST_NOT_ACCEPTED
	}
	c.server.mutex.RLock()
	session := c.server.multichannelSessions[id]
	c.server.mutex.RUnlock()
	if session == nil {
		delete(c.pendingBindings, id)
		return nt_status.NT_STATUS_USER_SESSION_DELETED
	}
	shared := session.shared
	shared.mutex.Lock()
	defer shared.mutex.Unlock()
	if shared.closed.Load() || c.clientGUID != shared.clientGUID {
		return nt_status.NT_STATUS_USER_SESSION_DELETED
	}
	if c.dialect != shared.dialect || c.cipher != shared.cipher || c.signingAlgorithm != shared.signingAlgorithm {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if !security.Verify(c.dialect, c.signingAlgorithm, session.signingKey, r.raw) {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	resp.session, resp.sign, resp.signingKey = session, true, session.signingKey
	if len(shared.channels) >= maxSessionChannels {
		delete(c.pendingBindings, id)
		return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
	}

	pending := c.pendingBindings[id]
	if pending == nil {
		if !c.hasSessionSlot() {
			return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
		}
		pending = &pendingChannelBinding{session: shared, auth: Session{preauthHash: c.preauthHash}}
		c.pendingBindings[id] = pending
	}
	if c.dialect == dialects.SMB2_DIALECT_3_1_1 {
		pending.auth.preauthHash = security.PreauthUpdate(pending.auth.preauthHash, r.raw)
	}

	token, who, status := c.authenticate(&pending.auth, req.SecurityBuffer)
	answer := commands.NewSessionSetupResponse()
	answer.SecurityBuffer = token
	resp.command = answer
	if status == nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
		if c.dialect == dialects.SMB2_DIALECT_3_1_1 {
			resp.onSent = func(wire []byte) { pending.auth.preauthHash = security.PreauthUpdate(pending.auth.preauthHash, wire) }
		}
		return status
	}
	delete(c.pendingBindings, id)
	if !status.IsSuccess() {
		return status
	}
	if who == nil || who.guest || who.anonymous || len(who.sessionKey) == 0 ||
		!strings.EqualFold(who.domain, session.Domain) || !strings.EqualFold(who.username, session.Username) {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	key := make([]byte, 16)
	copy(key, who.sessionKey)
	keys := security.DeriveKeysWithFullSessionKey(key, who.sessionKey, c.dialect, pending.auth.preauthHash, c.cipher)
	resp.signingKey = keys.Signing
	if session.encryptData {
		answer.SessionFlags = commands.SMB2_SESSION_FLAG_ENCRYPT_DATA
	}
	if !c.attachChannel(shared) {
		resp.signingKey = session.signingKey
		return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
	}
	c.sessions[id] = session
	c.channelSigningKeys[id] = keys.Signing
	return nt_status.NT_STATUS_SUCCESS
}

func (c *Connection) signingKey(session *Session) []byte {
	if session == nil {
		return nil
	}
	if key := c.channelSigningKeys[session.id]; key != nil {
		return key
	}
	return session.signingKey
}

func (c *Connection) opensFor(session *Session) map[uint64]*Open {
	if session != nil && session.shared != nil {
		return session.shared.opens
	}
	return c.opens
}

func (c *Connection) addOpen(open *Open) {
	c.opensFor(open.session)[open.id] = open
}

func (c *Connection) openCount() int {
	if !c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) {
		return len(c.opens)
	}
	c.server.channelBudgetMutex.Lock()
	defer c.server.channelBudgetMutex.Unlock()
	return c.channelBudget[openBudget]
}

func (c *Connection) adjustOpenCount(session *Session, delta int) bool {
	limit := c.server.config.MaxOpensPerConnection
	if !c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) {
		return delta <= limit-len(c.opens)
	}
	return c.adjustChannelBudget(session, openBudget, delta, limit)
}

func (c *Connection) adjustLockCount(open *Open, delta int) bool {
	limit := c.server.config.MaxLocksPerConnection
	if !c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) {
		if delta > 0 && delta > limit-c.locksHeld {
			return false
		}
		c.locksHeld += delta
		return true
	}
	return c.adjustChannelBudget(open.session, lockBudget, delta, limit)
}

func (c *Connection) adjustChannelBudget(session *Session, kind, delta, limit int) bool {
	c.server.channelBudgetMutex.Lock()
	defer c.server.channelBudgetMutex.Unlock()
	if session == nil || session.shared == nil {
		if delta > 0 && delta > limit-c.channelBudget[kind] {
			return false
		}
		c.channelBudget[kind] += delta
		return true
	}
	shared := session.shared
	if delta > 0 {
		for conn := range shared.channels {
			if delta > limit-conn.channelBudget[kind] {
				return false
			}
		}
	}
	for conn := range shared.channels {
		conn.channelBudget[kind] += delta
	}
	shared.budget[kind] += delta
	return true
}

func (c *Connection) attachChannel(shared *multichannelSession) bool {
	c.server.channelBudgetMutex.Lock()
	defer c.server.channelBudgetMutex.Unlock()
	if shared.budget[openBudget] > c.server.config.MaxOpensPerConnection-c.channelBudget[openBudget] ||
		shared.budget[lockBudget] > c.server.config.MaxLocksPerConnection-c.channelBudget[lockBudget] {
		return false
	}
	for kind, used := range shared.budget {
		c.channelBudget[kind] += used
	}
	shared.channels[c] = struct{}{}
	return true
}

func (c *Connection) removeChannel(session *Session) {
	shared := session.shared
	shared.mutex.Lock()
	defer shared.mutex.Unlock()
	if shared.closed.Load() {
		return
	}
	c.server.channelBudgetMutex.Lock()
	delete(shared.channels, c)
	for kind, used := range shared.budget {
		c.channelBudget[kind] -= used
	}
	c.server.channelBudgetMutex.Unlock()
	if len(shared.channels) == 0 {
		_ = c.logoff(&request{session: session}, &response{})
	}
}
