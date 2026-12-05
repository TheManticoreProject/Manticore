package client

import (
	"fmt"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	spnego_ntlm_negotiate_flags "github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/signing"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// ntStatusMoreProcessingRequired (STATUS_MORE_PROCESSING_REQUIRED) is the status
// a server returns on the challenge leg of an extended-security session setup to
// signal that it expects the follow-up AUTHENTICATE message.
const ntStatusMoreProcessingRequired = 0xC0000016

// Session represents an established session between the client and server
type Session struct {
	// The SMB connection associated with this session
	Client *Client

	// SessionKey is the user session key. A peer can negotiate its protection
	// at tree connect. SMB message signing uses the connection signing key.
	SessionKey []byte

	sessionKeyProtected bool

	// The 2-byte UID for this session
	SessionUID uint16

	// TreeID is the TID of the tree connect currently selected for outbound
	// commands (file I/O, etc.). It is populated by Client.TreeConnect.
	TreeID uint16

	// The credentials for this session
	Credentials *credentials.Credentials

	// Guest reports that the server logged the user on as a guest
	// (SMB_SETUP_GUEST in the response's Action field) rather than as the
	// identity the credentials name. A guest session does not sign.
	Guest bool
}

func (s *Session) SessionSetup() error {
	if !s.Client.Transport.IsConnected() {
		return fmt.Errorf("transport is not connected")
	}

	// The NTLM challenge/response path and the second authentication phase both
	// build an authentication context from s.Credentials. Reject nil credentials
	// up front with a clear error instead of dereferencing a nil pointer later.
	if s.Credentials == nil {
		return fmt.Errorf("session setup requires credentials but none were provided")
	}

	// Prepare and send a NTLMSSP NEGOTIATE message =============================================================================================
	requestStep1Msg := message.NewMessage()
	sessionSetupCmd := commands.NewSessionSetupAndxRequest()

	// Here put the common logic for all session setup commands
	requestStep1Msg.Header.Command = codes.SMB_COM_SESSION_SETUP_ANDX
	requestStep1Msg.Header.Flags = flags.Flags(flags.FLAGS_CANONICALIZED_PATHS | flags.FLAGS_CASE_INSENSITIVE)
	requestStep1Msg.Header.Flags2 = flags2.Flags2(flags2.FLAGS2_NT_STATUS_ERROR_CODES | flags2.FLAGS2_LONG_NAMES_ALLOWED | flags2.FLAGS2_EXTENDED_SECURITY)

	// Add Unicode support if server supports it
	if s.Client.Connection.Server.Capabilities&capabilities.CAP_UNICODE == capabilities.CAP_UNICODE {
		requestStep1Msg.Header.Flags2 |= flags2.Flags2(flags2.FLAGS2_UNICODE)
	}

	// Set message signing flags based on server security mode
	if s.Client.Connection.Server.SecurityMode.IsSecuritySignatureEnabled() ||
		s.Client.Connection.Server.SecurityMode.IsSecuritySignatureRequired() {
		requestStep1Msg.Header.Flags2 |= flags2.Flags2(flags2.FLAGS2_SECURITY_SIGNATURE)
	}

	// Set process ID and multiplex ID
	requestStep1Msg.Header.SetPID(clientProcessID)
	requestStep1Msg.Header.MID = s.Client.Connection.nextMID()
	requestStep1Msg.Header.TID = 65535
	requestStep1Msg.Header.UID = 0

	// The client declares its own receive buffer here. Narrowing the server's
	// 32-bit advertised value into this 16-bit field discards its high half, and a
	// server advertising an exact multiple of 65536 — 65536 itself is common —
	// would be told the client can receive nothing.
	maxBufferSize := s.Client.MaxBufferSize
	if maxBufferSize == 0 {
		maxBufferSize = DefaultMaxBufferSize
	}
	sessionSetupCmd.MaxBufferSize = types.USHORT(maxBufferSize)
	setSessionSetupClientProperties(sessionSetupCmd, s.Client.Connection)

	// NativeOS / NativeLanMan are informational strings, but they MUST NOT be empty:
	// strict servers (e.g. Windows Server 2016) reject a SESSION_SETUP_ANDX whose
	// NativeOS/NativeLanMan are empty, replying with a DOS-class error and an empty
	// security blob — which then fails SPNEGO parsing with "asn1: sequence truncated".
	// Default them when the caller left them blank so every caller interoperates.
	sessionSetupCmd.NativeOS = s.Client.NativeOS
	sessionSetupCmd.NativeLanMan = s.Client.NativeLanMan
	if sessionSetupCmd.NativeOS == "" {
		sessionSetupCmd.NativeOS = DefaultNativeOS
	}
	if sessionSetupCmd.NativeLanMan == "" {
		sessionSetupCmd.NativeLanMan = DefaultNativeLanMan
	}

	// Track whether step 1 used the extended-security (NTLMSSP) challenge/response
	// path. Only that path performs the second-step authenticate exchange below;
	// the share-level and plaintext paths complete in a single round trip.
	useExtendedSecurity := false

	// The authentication context spans both steps. State the exchange accumulates
	// in step 1 — the NEGOTIATE message the AUTHENTICATE MIC is computed over, and
	// the mech list its mechListMIC covers — is only available to step 2 if the
	// same context is carried across, so it is declared here rather than in either
	// branch.
	var authCtx *spnego.AuthContext

	// Check if we're using share level access control
	if s.Client.Connection.Server.SecurityMode.SupportsShareLevelAccessControl() {
		// Share level access control is required by the server
		// If no authentication has been performed on the SMB connection, use anonymous authentication

		// Parameters
		sessionSetupCmd.VcNumber = types.USHORT(0x0000)
		sessionSetupCmd.SessionKey = s.Client.Connection.Server.SessionKey
		sessionSetupCmd.OEMPasswordLen = types.USHORT(0x0000)
		sessionSetupCmd.UnicodePasswordLen = types.USHORT(0x0000)

		// Data section - for null session, use empty strings
		sessionSetupCmd.OEMPassword = []types.UCHAR{}
		sessionSetupCmd.UnicodePassword = []types.UCHAR{}

	} else {
		// User level access control is required by the server.
		// Reuse of an existing session for the same credentials is handled by
		// Client.SessionSetup, which consults Connection.SessionTable before
		// reaching this authentication path.

		// Handle authentication based on server capabilities
		if s.Client.Connection.Server.SecurityMode.SupportsChallengeResponseAuth() {
			// Server supports challenge/response authentication
			// Determine authentication type based on policies
			useExtendedSecurity = true

			sessionSetupCmd.VcNumber = types.USHORT(0x0000)
			sessionSetupCmd.SessionKey = s.Client.Connection.Server.SessionKey

			useUnicode := s.Client.Connection.Server.Capabilities&capabilities.CAP_UNICODE == capabilities.CAP_UNICODE

			authCtx = spnego.NewAuthContext(
				spnego.AuthTypeNTLM,
				s.Credentials.Domain,
				s.Credentials.Username,
				s.Credentials.Password,
				s.Client.Workstation,
				useUnicode,
			)
			// Pass-the-hash: when an NT hash is supplied, authenticate from it instead of the password.
			authCtx.NTHash = s.Credentials.GetNTHash()

			negotiateFlags := spnego_ntlm_negotiate_flags.NegotiateFlags(
				spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_NTLM |
					// Extended session security (NTLM2) is required to derive a session key:
					// it forces the server's CHALLENGE to set the flag, so the AUTHENTICATE
					// takes the NTLMv2 path and computes the SessionBaseKey ([MS-NLMP] 3.3.2).
					// Without it the NTLMv1 path runs and no key is derived, so SMB message
					// signing (required by hardened servers, e.g. Windows Server 2003+) cannot
					// be activated.
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY |
					// Key exchange, so the signing key is a random key of the client's
					// choosing rather than the SessionBaseKey derived from the
					// credentials. The server only offers it back in its CHALLENGE if it
					// is requested here.
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_KEY_EXCH |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_SIGN |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_ALWAYS_SIGN |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_128 |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_56 |
					spnego_ntlm_negotiate_flags.NTLMSSP_REQUEST_TARGET |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_TARGET_INFO |
					spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_VERSION,
			)
			if useUnicode && !negotiateFlags.HasFlag(spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_UNICODE) {
				negotiateFlags |= spnego_ntlm_negotiate_flags.NTLMSSP_NEGOTIATE_UNICODE
			}

			v := &version.Version{
				ProductMajorVersion: 5,
				ProductMinorVersion: 1,
				ProductBuild:        0,
				Reserved:            [3]byte{0, 0, 0},
				NTLMRevision:        version.NTLMSSP_REVISION_W2K3,
			}
			negotiateToken, err := authCtx.CreateNegotiateToken(negotiateFlags, v)
			if err != nil {
				return fmt.Errorf("failed to create negotiate token: %v", err)
			}
			sessionSetupCmd.SecurityBlob = negotiateToken
		} else {
			// Server doesn't support challenge/response authentication

			// Use plaintext authentication
			sessionSetupCmd.VcNumber = types.USHORT(0x0000)
			sessionSetupCmd.SessionKey = s.Client.Connection.Server.SessionKey

			if s.Credentials == nil {
				return fmt.Errorf("plaintext authentication requires credentials but none were provided")
			}
			password := s.Credentials.Password

			// Check if Unicode is supported
			if s.Client.Connection.Server.Capabilities&capabilities.CAP_UNICODE == capabilities.CAP_UNICODE {
				// Send password in Unicode
				sessionSetupCmd.UnicodePassword = []types.UCHAR(utf16.EncodeUTF16LE(password))
				sessionSetupCmd.UnicodePasswordLen = types.USHORT(len(sessionSetupCmd.UnicodePassword))
				sessionSetupCmd.OEMPasswordLen = types.USHORT(0x0000)
				sessionSetupCmd.OEMPassword = []types.UCHAR{}
			} else {
				// Send password in OEM format
				sessionSetupCmd.OEMPassword = []types.UCHAR(password)
				sessionSetupCmd.OEMPasswordLen = types.USHORT(len(sessionSetupCmd.OEMPassword))
				sessionSetupCmd.UnicodePasswordLen = types.USHORT(0x0000)
				sessionSetupCmd.UnicodePassword = []types.UCHAR{}
			}
		}
	}
	requestStep1Msg.AddCommand(sessionSetupCmd)

	marshalledMessage, err := requestStep1Msg.Marshal()
	if err != nil {
		return fmt.Errorf("failed to marshal negotiate message: %v", err)
	}

	// A connection that is already signing, because an earlier session on it
	// established the key, signs every request on it, a later session setup
	// included, with that key at the connection's running sequence ([MS-SMB]
	// 3.2.5.3, [MS-CIFS] 3.2.4.2.4). The new session's own key never replaces it.
	signingAlreadyActive := s.Client.Connection.IsSigningActive
	step1ResponseSequence, step1Signed := s.Client.signOutgoing(marshalledMessage)

	// Send the message
	_, err = s.Client.Transport.Send(marshalledMessage)
	if err != nil {
		return fmt.Errorf("failed to send negotiate message: %v", err)
	}

	// Wait for a NTLMSSP CHALLENGE response message =============================================================================================

	rawResponseMessage, err := s.Client.Transport.Receive()
	if err != nil {
		return fmt.Errorf("failed to receive response message: %v", err)
	}
	if step1Signed {
		if err := s.Client.verifyIncoming(rawResponseMessage, step1ResponseSequence); err != nil {
			return fmt.Errorf("session setup challenge response: %v", err)
		}
	}

	responseMsg := message.NewMessage()
	err = responseMsg.Unmarshal(rawResponseMessage)
	if err != nil {
		return fmt.Errorf("failed to unmarshal response message: %v", err)
	}

	if responseMsg.Header.Command != codes.SMB_COM_SESSION_SETUP_ANDX {
		return fmt.Errorf("unexpected response command: %d", responseMsg.Header.Command)
	}

	challengeResponse, ok := responseMsg.Command.(*commands.SessionSetupAndxResponse)
	if !ok {
		return fmt.Errorf("failed to cast response command to SessionSetupAndxResponse")
	}

	// Share-level and plaintext authentication complete in a single round trip.
	// Only the extended-security (NTLMSSP) path continues to the authenticate
	// step below; for the other paths the step-1 response is the final response,
	// so validate its status and finalize here instead of treating the response
	// as an NTLMSSP challenge.
	if !useExtendedSecurity {
		if responseMsg.Header.Status != 0x00 {
			if name := nt_status.NT_STATUS(responseMsg.Header.Status).Name(); name != "" {
				return fmt.Errorf("session setup failed: %s (0x%08x)", name, responseMsg.Header.Status)
			}
			return fmt.Errorf("session setup failed: 0x%08x", responseMsg.Header.Status)
		}
		s.SessionUID = responseMsg.Header.UID
		return nil
	}

	// Prepare and send a NTLMSSP AUTH message ==================================================================================================

	// Server supports challenge/response authentication
	// Determine authentication type based on policies

	// Step 2 continues the context step 1 started. Building a second one here would
	// discard the retained NEGOTIATE message and mech list, leaving the AUTHENTICATE
	// unable to compute either MIC.
	if authCtx == nil {
		return fmt.Errorf("session setup reached the authenticate step without an authentication context")
	}

	requestStep2Msg := message.NewMessage()
	requestStep2Msg.Header.Command = codes.SMB_COM_SESSION_SETUP_ANDX
	requestStep2Msg.Header.Flags = requestStep1Msg.Header.Flags
	requestStep2Msg.Header.Flags2 = requestStep1Msg.Header.Flags2
	requestStep2Msg.Header.SetPID(requestStep1Msg.Header.GetPID())
	// The second leg is a request in its own right and takes its own MID; only
	// the PID is shared, because both legs come from the same process.
	requestStep2Msg.Header.MID = s.Client.Connection.nextMID()
	requestStep2Msg.Header.TID = requestStep1Msg.Header.TID
	// Here we need to set the UID to the UID of the response message
	requestStep2Msg.Header.UID = responseMsg.Header.UID
	// Save the session UID
	s.SessionUID = requestStep2Msg.Header.UID

	sessionSetupStep2Cmd := commands.NewSessionSetupAndxRequest()
	sessionSetupStep2Cmd.VcNumber = sessionSetupCmd.VcNumber
	sessionSetupStep2Cmd.SessionKey = sessionSetupCmd.SessionKey
	sessionSetupStep2Cmd.Capabilities = sessionSetupCmd.Capabilities
	// The AUTHENTICATE (second) leg is a full SESSION_SETUP_ANDX request and MUST
	// repeat the connection parameters from the first leg. In particular the
	// server validates MaxBufferSize against its minimum on every leg
	// ([MS-CIFS] 2.2.4.6; Samba's smbd/sesssetup.c rejects smb_bufsize <
	// SMB_BUFFER_SIZE_MIN with ERRSRV/ERRerror), so leaving it at the zero value
	// makes a server that already accepted the NTLM credentials still fail the
	// session setup. Carry over MaxBufferSize, MaxMpxCount and the native OS/LanMan
	// strings just as the first leg sent them.
	sessionSetupStep2Cmd.MaxBufferSize = sessionSetupCmd.MaxBufferSize
	sessionSetupStep2Cmd.MaxMpxCount = sessionSetupCmd.MaxMpxCount
	sessionSetupStep2Cmd.NativeOS = sessionSetupCmd.NativeOS
	sessionSetupStep2Cmd.NativeLanMan = sessionSetupCmd.NativeLanMan

	// The extended-security challenge leg MUST come back with
	// STATUS_MORE_PROCESSING_REQUIRED (or, on some servers, STATUS_SUCCESS) and a
	// non-empty NTLMSSP CHALLENGE security blob. If the server instead rejected our
	// NEGOTIATE token it returns an error status and/or an empty blob; surface that
	// directly here rather than feeding an empty buffer to the SPNEGO parser, which
	// would otherwise fail with the opaque "asn1: syntax error: sequence truncated".
	if responseMsg.Header.Status != 0x00000000 && responseMsg.Header.Status != ntStatusMoreProcessingRequired {
		if name := nt_status.NT_STATUS(responseMsg.Header.Status).Name(); name != "" {
			return fmt.Errorf("session setup challenge failed: %s (0x%08x)", name, responseMsg.Header.Status)
		}
		return fmt.Errorf("session setup challenge failed: 0x%08x", responseMsg.Header.Status)
	}
	if len(challengeResponse.SecurityBlob) == 0 {
		return fmt.Errorf("server returned an empty security blob in the session setup challenge (status 0x%08x); the server rejected the SPNEGO/NTLMSSP negotiate token", responseMsg.Header.Status)
	}

	authenticateToken, err := authCtx.CreateAuthenticateTokenFromChallengeToken(challengeResponse.SecurityBlob)
	if err != nil {
		return fmt.Errorf("failed to process challenge token: %v", err)
	}

	// Retain the server identity (NetBIOS/DNS names, OS version) advertised in the
	// NTLM CHALLENGE so callers can read it after authentication.
	if id, ok := authCtx.ServerIdentity(); ok {
		srv := s.Client.Connection.Server
		srv.NetBIOSComputerName = id.NetBIOSComputerName
		srv.NetBIOSDomainName = id.NetBIOSDomainName
		srv.DNSComputerName = id.DNSComputerName
		srv.DNSDomainName = id.DNSDomainName
		srv.OSVersionMajor = id.OSVersionMajor
		srv.OSVersionMinor = id.OSVersionMinor
		srv.OSVersionBuild = id.OSVersionBuild
	}
	s.Client.Connection.Server.SupportsNTLMv2 = authCtx.SupportsExtendedSessionSecurity()

	sessionSetupStep2Cmd.SecurityBlob = authenticateToken

	requestStep2Msg.AddCommand(sessionSetupStep2Cmd)

	// Determine whether to activate SMB message signing. Signing is activated
	// whenever the server offers it, whether it enables or requires it: the
	// header of this request already carries SMB_FLAGS2_SECURITY_SIGNATURE in
	// both cases, which is how a client asks a server that merely enables
	// signing to turn it on ([MS-SMB] 3.2.5.2). Signing only when the server
	// demands it leaves the request unsigned after asking for signing, and a
	// server that took the request at its word then rejects everything that
	// follows. The SMB2 client makes the same decision the same way.
	//
	// The MAC key is the session key derived from the NTLM exchange above. The
	// AUTHENTICATE request is the first signed message (sequence number 0) and
	// bootstraps signing for the connection.
	//
	// Only the first session to activate signing does this. On a connection that
	// is already signing, this setup is signed like any other request and leaves
	// the connection's key and sequence alone.
	signingKey := authCtx.GetSessionKey()
	signingState := s.Client.Connection.Server.SigningState
	if !signingAlreadyActive && signingState == SigningStateRequired && len(signingKey) == 0 {
		return fmt.Errorf("server requires SMB signing but no session key was derived (signing requires the NTLMv2/extended-security path)")
	}
	// A server that only enables signing leaves it to the client, so an exchange
	// that derived no key simply does not sign rather than failing.
	signMessages := !signingAlreadyActive && signingState != SigningStateDisabled && len(signingKey) != 0

	marshalledStep2, err := requestStep2Msg.Marshal()
	if err != nil {
		return fmt.Errorf("failed to marshal step 2 message: %v", err)
	}

	// Signing is armed before the AUTHENTICATE is sent, since that request is the
	// first signed message, but it only stays armed if the setup succeeds. A
	// rejected or unverifiable exchange restores the connection's previous signing
	// state rather than leaving it keyed to a session that was never established.
	authenticated := false
	if signMessages {
		previousKey := s.Client.Connection.SigningSessionKey
		previousActive := s.Client.Connection.IsSigningActive
		defer func() {
			if !authenticated || !signMessages {
				s.Client.Connection.SigningSessionKey = previousKey
				s.Client.Connection.IsSigningActive = previousActive
			}
		}()

		s.Client.Connection.SigningSessionKey = signingKey
		s.Client.Connection.IsSigningActive = true
		signing.Sign(signingKey, marshalledStep2, 0)
	}
	step2ResponseSequence, step2Signed := uint32(0), false
	if signingAlreadyActive {
		step2ResponseSequence, step2Signed = s.Client.signOutgoing(marshalledStep2)
	}

	// Send the message
	_, err = s.Client.Transport.Send(marshalledStep2)
	if err != nil {
		return fmt.Errorf("failed to send negotiate message: %v", err)
	}

	// Wait for a response message =============================================================================================

	rawAuthResponse, err := s.Client.Transport.Receive()
	if err != nil {
		return fmt.Errorf("failed to receive response message: %v", err)
	}
	if step2Signed {
		if err := s.Client.verifyIncoming(rawAuthResponse, step2ResponseSequence); err != nil {
			return fmt.Errorf("session setup response: %v", err)
		}
	}

	authResponseMsg := message.NewMessage()
	err = authResponseMsg.Unmarshal(rawAuthResponse)
	if err != nil {
		return fmt.Errorf("failed to unmarshal response message: %v", err)
	}

	if authResponseMsg.Header.Command != codes.SMB_COM_SESSION_SETUP_ANDX {
		return fmt.Errorf("unexpected response command: %d", authResponseMsg.Header.Command)
	}

	authResponse, ok := authResponseMsg.Command.(*commands.SessionSetupAndxResponse)
	if !ok {
		return fmt.Errorf("failed to cast response command to SessionSetupAndxResponse")
	}

	if authResponseMsg.Header.Status != 0x00 {
		if name := nt_status.NT_STATUS(authResponseMsg.Header.Status).Name(); name != "" {
			return fmt.Errorf("session setup failed: %s (0x%08x)", name, authResponseMsg.Header.Status)
		}
		return fmt.Errorf("session setup failed: 0x%08x", authResponseMsg.Header.Status)
	}

	// Retain the server's native OS string from the SESSION_SETUP response. The final
	// (AUTHENTICATE) response is authoritative; fall back to the challenge response if
	// the server only populated it there.
	if osName := authResponse.NativeOSString(); osName != "" {
		s.Client.Connection.Server.OSName = osName
	} else if osName := challengeResponse.NativeOSString(); osName != "" {
		s.Client.Connection.Server.OSName = osName
	}

	// Signing MUST NOT be activated for a guest or an anonymous logon ([MS-SMB]
	// 3.2.5.3): neither shares a key with the server, which does not sign its
	// response. A guest bit from a server that requires signing is refused, since
	// accepting it would let anyone able to alter the unsigned response strip
	// signing from the connection by setting that bit. An anonymous logon is not
	// refused there: Windows grants one, unsigned, even when it requires signing.
	s.Guest = authResponse.Action&commands.SMB_SETUP_GUEST != 0
	if s.Guest || authCtx.IsAnonymous() {
		if s.Guest && signMessages && signingState == SigningStateRequired {
			return fmt.Errorf("server granted a guest session, which cannot sign, but requires signing")
		}
		// Clearing signMessages makes the deferred restore undo the arming.
		signMessages = false
		signingKey = nil
	} else if err := authCtx.VerifyServerMechListMIC(authResponse.SecurityBlob); err != nil {
		return fmt.Errorf("session setup: %w", err)
	}

	// When this setup activated signing, verify the signature on the successful
	// AUTHENTICATE response before publishing the session key and arming the
	// per-message sequence counter.
	if signMessages {
		if !signing.Verify(signingKey, rawAuthResponse, 1) {
			return fmt.Errorf("session setup response failed SMB signature verification")
		}
		// The AUTHENTICATE request used sequence 0 and its response sequence 1, so the
		// next outbound request uses sequence 2.
		s.Client.Connection.ClientNextSendSequenceNumber = signing.NextRequestSequenceNumber(0)
	}

	s.SessionKey = signingKey
	s.sessionKeyProtected = false
	authenticated = true
	return nil
}
