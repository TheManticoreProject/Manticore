package client

import (
	"crypto/rand"
	"fmt"
	"slices"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
)

// Negotiate performs the SMB2 NEGOTIATE exchange, offering the full range of
// SMB 2.0.2 through 3.1.1 dialects and capturing the server's chosen dialect,
// security mode, capabilities, maximum transfer sizes, GUID, timestamps, and
// GSS security buffer.
//
// For the SMB 3.1.1 dialect the request carries the pre-authentication
// integrity (SHA-512) and encryption (AES-256-GCM/CCM, AES-128-GCM/CCM)
// negotiate contexts, and the running pre-auth integrity hash is seeded from
// the exact NEGOTIATE request and response bytes (MS-SMB2 3.1.4.2).
//
// NEGOTIATE uses MessageId 0 and SessionId 0, as required by the spec.
func (c *Client) Negotiate() error {
	profile := c.profile()

	req := commands.NewNegotiateRequest()
	for _, dialect := range profile.Dialects {
		req.AddDialect(dialect)
	}
	req.ClientGuid = c.ClientGuid
	req.SecurityMode = profile.SecurityMode
	// MS-SMB2 2.2.3 reserves Capabilities for SMB 3.x offers.
	if slices.ContainsFunc(req.Dialects, security.IsSMB3) {
		req.Capabilities = profile.Capabilities
	}

	// Retain what was offered: the secure-negotiate validation performed after a
	// tree connect replays these exact values for the server to confirm.
	c.Connection.OfferedDialects = append([]dialects.Dialect(nil), req.Dialects...)
	c.Connection.ClientCapabilities = req.Capabilities
	c.Connection.ClientSecurityMode = req.SecurityMode

	// SMB 3.1.1 negotiate contexts: pre-auth integrity (SHA-512 + random salt),
	// encryption ciphers in preference order, and the server's hostname (so a
	// virtual-hosted server can select the correct node). The transport-level
	// encryption offer is for QUIC ([MS-SMB2] 3.2.4.2.2.2).
	// Contexts are sent only when 3.1.1 is offered: otherwise
	// [MS-SMB2] 2.2.3 reserves the NegotiateContext fields, and the
	// ClientStartTime they overlay MUST be zero.
	if offersSMB311(req.Dialects) {
		salt := make([]byte, profile.PreauthSaltLength)
		if _, err := rand.Read(salt); err != nil {
			return fmt.Errorf("negotiate: failed to generate pre-auth salt: %w", err)
		}
		serverName := c.Connection.ServerName
		if serverName == "" && c.Connection.Server.Host != nil {
			serverName = c.Connection.Server.Host.String()
		}
		req.Contexts = []*commands.NegotiateContext{
			commands.NewPreauthIntegrityContext(salt),
			commands.NewEncryptionContext(profile.Ciphers),
			commands.NewNetnameContext(serverName),
		}
		if len(profile.SigningAlgorithms) > 0 {
			req.Contexts = append(req.Contexts,
				commands.NewSigningCapabilitiesContext(profile.SigningAlgorithms))
		}
		if len(profile.CompressionAlgorithms) > 0 {
			req.Contexts = append(req.Contexts,
				commands.NewCompressionCapabilitiesContext(profile.CompressionAlgorithms,
					commands.SMB2_COMPRESSION_CAPABILITIES_FLAG_NONE))
		}
	}

	// Seed the pre-auth integrity hash with 64 zero bytes; it is folded with the
	// NEGOTIATE request and response bytes below.
	c.Connection.PreauthIntegrityHashValue = make([]byte, security.PreauthHashSize)

	msg := c.newRequest(req)
	// NEGOTIATE is sent before any session exists; SessionId MUST be 0.
	msg.Header.SessionId = 0

	response, err := c.sendReceive(msg, "Negotiate")
	if err != nil {
		return err
	}

	// Fold the exact request and response wire bytes into the pre-auth hash.
	c.Connection.PreauthIntegrityHashValue = security.PreauthUpdate(c.Connection.PreauthIntegrityHashValue, c.lastSentBytes)
	c.Connection.PreauthIntegrityHashValue = security.PreauthUpdate(c.Connection.PreauthIntegrityHashValue, c.lastRecvBytes)

	if status := statusFromResponse(response); status != 0x00000000 {
		return fmt.Errorf("negotiate failed: 0x%08x", status)
	}

	negotiateResponse, ok := response.Command.(*commands.NegotiateResponse)
	if !ok {
		return fmt.Errorf("unexpected negotiate response command: %T", response.Command)
	}

	// [MS-SMB2] 3.2.5.2: "If the DialectRevision field in the SMB2 NEGOTIATE
	// Response is equal to one of the values in the Dialects field of the SMB2
	// NEGOTIATE request, the client MUST set Connection.Dialect to
	// DialectRevision. Otherwise, the client MUST close the connection and SHOULD
	// fail the application request." Returning an error here fails the request and
	// leaves the transport for the caller to close. This also rejects the wildcard
	// revision (0x02FF), which the engine's native NEGOTIATE never offers: it is
	// valid only in reply to a multi-protocol negotiate, handled a layer up.
	if !dialectOffered(c.Connection.OfferedDialects, negotiateResponse.DialectRevision) {
		return fmt.Errorf("negotiate: server selected dialect %s (0x%04x), which the client did not offer",
			negotiateResponse.DialectRevision, uint16(negotiateResponse.DialectRevision))
	}

	c.ApplyNegotiateResponse(negotiateResponse)

	return nil
}

// dialectOffered reports whether the server-selected dialect is one of the
// dialects the client offered, the precondition [MS-SMB2] 3.2.5.2 places on
// setting Connection.Dialect.
func dialectOffered(offered []dialects.Dialect, selected dialects.Dialect) bool {
	for _, d := range offered {
		if d == selected {
			return true
		}
	}
	return false
}

// ApplyNegotiateResponse records the negotiated connection state — selected
// dialect, server security mode, capabilities, maximum transfer sizes, GUID,
// timestamps, and GSS security buffer — from an SMB2 NEGOTIATE response.
//
// It is shared by Negotiate, which exchanges the response on the transport, and
// by the generic SMB client (network/smb/client), which may hand over a response
// already exchanged as part of a multi-protocol negotiate. Because NEGOTIATE
// occupies MessageId 0, the next request on the connection uses MessageId 1; this
// is set here for the handoff path (in the Negotiate path the MessageId has
// already advanced past 0).
func (c *Client) ApplyNegotiateResponse(negotiateResponse *commands.NegotiateResponse) {
	server := c.Connection.Server
	c.Connection.Dialect = negotiateResponse.DialectRevision
	server.SecurityMode = negotiateResponse.SecurityMode
	server.Capabilities = negotiateResponse.Capabilities
	server.MaxTransactSize = negotiateResponse.MaxTransactSize
	server.MaxReadSize = negotiateResponse.MaxReadSize
	server.MaxWriteSize = negotiateResponse.MaxWriteSize
	server.ServerGuid = negotiateResponse.ServerGuid
	server.SystemTime = negotiateResponse.SystemTime
	server.ServerStartTime = negotiateResponse.ServerStartTime
	server.SecurityBuffer = negotiateResponse.SecurityBuffer

	// SMB 3.1.1: record the server's chosen cipher, pre-auth hash algorithm,
	// and signing algorithm from the returned negotiate contexts.
	if negotiateResponse.DialectRevision == dialects.SMB2_DIALECT_3_1_1 {
		c.Connection.Cipher = commands.SelectedCipher(negotiateResponse.Contexts)
		c.Connection.PreauthIntegrityHashId = commands.SelectedPreauthHash(negotiateResponse.Contexts)
		c.Connection.SigningAlgorithmId = commands.SelectedSigningAlgorithm(negotiateResponse.Contexts)
		c.Connection.CompressionAlgorithms = commands.SelectedCompressionAlgorithms(negotiateResponse.Contexts)
	}

	if c.Connection.MessageId == 0 {
		c.Connection.MessageId = 1
	}
}

// offersSMB311 reports whether the offered dialect list includes SMB 3.1.1.
func offersSMB311(offered []dialects.Dialect) bool {
	for _, d := range offered {
		if d == dialects.SMB2_DIALECT_3_1_1 {
			return true
		}
	}
	return false
}
