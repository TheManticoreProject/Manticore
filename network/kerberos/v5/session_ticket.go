package kerberos

import (
	"bytes"
	"time"

	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

type sessionTicket struct {
	raw        []byte
	key        []byte
	etype      int
	start, end time.Time
}

// ServiceTicketForSession returns the raw service ticket, key and key enctype
// for a new application session. It may reuse a valid KDC-issued ticket within
// the same credential-backed client. Establish a new authenticator and GSS
// context for every session (RFC 4120 §3.2.2).
//
// The client must already have a TGT or a preloaded ticket for this SPN. As
// with GetTGS, use the same client for sequential calls.
func (c *KerberosClient) ServiceTicketForSession(spn string) (ticket, key []byte, etype int, err error) {
	var sessionSPN string
	if c.credentialTGT && !c.hasPreloadedServiceTicket(spn) {
		sessionSPN = spn
		if cached, ok := c.sessionTickets[spn]; ok {
			now := c.now()
			if !now.Before(cached.start) && now.Before(cached.end) {
				return bytes.Clone(cached.raw), bytes.Clone(cached.key), cached.etype, nil
			}
			c.evictSessionTicket(spn)
		}
	}
	_, ticket, key, etype, err = c.getTGS(spn, true, sessionSPN)
	return ticket, key, etype, err
}

func (c *KerberosClient) cacheSessionTicket(spn string, raw []byte, reply *messages.EncTGSRepPart) {
	c.evictSessionTicket(spn)
	start := reply.StartTime
	if start.IsZero() {
		start = reply.AuthTime
	}
	now := c.now()
	if start.IsZero() || now.Before(start) || !now.Before(reply.EndTime) || reply.Flags.At(messages.TicketFlagInvalid) != 0 {
		return
	}
	if c.sessionTickets == nil {
		c.sessionTickets = make(map[string]sessionTicket)
	}
	c.sessionTickets[spn] = sessionTicket{
		raw: bytes.Clone(raw), key: bytes.Clone(reply.Key.KeyValue), etype: reply.Key.KeyType,
		start: start, end: reply.EndTime,
	}
}

func (c *KerberosClient) evictSessionTicket(spn string) {
	if cached, ok := c.sessionTickets[spn]; ok {
		clear(cached.key)
		delete(c.sessionTickets, spn)
	}
}

func (c *KerberosClient) clearSessionTickets() {
	for _, cached := range c.sessionTickets {
		clear(cached.key)
	}
	c.sessionTickets = nil
}
