package rpcserver

import (
	"encoding/asn1"
	"encoding/binary"
	"fmt"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/logger"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
)

// NTLMAuth configures the NTLM-authenticated binds an endpoint accepts
// (RPC_C_AUTHN_WINNT, auth_type 10).
type NTLMAuth struct {
	// CredentialLookup resolves a claimed identity to its NT hash; false means
	// the identity is unknown and the bind's AUTH3 fails.
	CredentialLookup func(domain, username string) (ntHash [16]byte, ok bool)

	// TargetName is the name advertised in the CHALLENGE, and TargetType says
	// whether it names a domain or a server.
	TargetName string
	TargetType challenge.TargetType

	// TargetInfo is the AV_PAIR list advertised in the CHALLENGE (see
	// targetinfo.BuildServerTargetInfo). Clients such as impacket require
	// MsvAvDnsComputerName in it.
	TargetInfo []byte

	// AllowSPNEGONTLM also accepts NTLM through the RPC Negotiate provider
	// with CredentialLookup. Its challenge and verification are local.
	AllowSPNEGONTLM bool
}

// EnableNTLM makes the endpoint accept NTLM-authenticated binds at the
// connect, packet, integrity and privacy levels. Call it before the dispatcher
// serves any association.
func (d *Dispatcher) EnableNTLM(auth NTLMAuth) {
	d.ntlm = &auth
}

// OnAcceptContext registers a hook invoked with each authenticated bind's SPNEGO
// acceptor, just after it is created and before the client's NEGOTIATE is answered.
// It is the inbound-relay seam: the hook may set the acceptor's ChallengeProvider to
// source the CHALLENGE from an upstream target (so the client commits to the target's
// nonce and TargetInfo) and its CredentialLookup to forward the captured AUTHENTICATE
// (available verbatim as the acceptor's RawAuthenticateToken) and refuse local
// admission. EnableNTLM must also be called so the endpoint accepts authenticated
// binds; in relay mode an empty NTLMAuth{} suffices, since the CHALLENGE comes from the
// provider. It mirrors the SMB server's Config.OnAcceptContext. Call before the
// dispatcher serves any association.
func (d *Dispatcher) OnAcceptContext(fn func(accept *spnego.AcceptContext)) {
	d.onAcceptContext = fn
}

// authState is what an authenticated bind established on an association.
type authState struct {
	authType  uint8
	authLevel uint8
	contextID uint32
	acceptor  *spnego.AcceptContext
	kerberos  *gssapi.SecContext
	// sec protects requests and responses after credential verification.
	sec *security.Context
	// established records a verified security exchange.
	established bool
	// offeredMechanisms retains the original SPNEGO offer until the selected
	// mechanism supplies its first token when NTLM was not offered optimistically.
	offeredMechanisms []asn1.ObjectIdentifier
	kerberosMechList  []byte
	// verifiedPresentations records the confirmed interface for each ID in the
	// current security context. Association.Handle serializes its use.
	verifiedPresentations map[uint16]struct{}
}

func (a *Association) continueAuth(trailer *pdu.SecTrailer, token []byte) (*authState, []byte, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	state := a.auth
	if state == nil || state.established ||
		trailer.AuthType != state.authType || trailer.AuthLevel != state.authLevel || trailer.AuthContextID != state.contextID {
		return nil, nil, fmt.Errorf("continuation does not match a pending security context")
	}
	switch state.authType {
	case pdu.AuthTypeGSSNegotiate:
		if state.kerberos != nil {
			reply, err := state.nextSPNEGOKerberos(token)
			return state, reply, err
		}
		reply, err := state.nextSPNEGONTLM(token)
		return state, reply, err
	case pdu.AuthTypeGSSKerberos:
		if err := state.kerberos.AcceptDCEReply(token); err != nil {
			return nil, nil, err
		}
		state.kerberos = nil
		state.established = true
		return state, nil, nil
	default:
		return nil, nil, fmt.Errorf("the bound provider does not continue via alter_context")
	}
}

// protectsMessages reports whether the level signs (and possibly seals) every
// request and response.
func (s *authState) protectsMessages() bool {
	return s.authLevel >= pdu.AuthLevelPkt
}

// startAuth processes the first security token and returns the pending or
// established state and the token to send in the bind acknowledgment.
func (d *Dispatcher) startAuth(trailer *pdu.SecTrailer, token []byte, packetFlags pdu.PFCFlags) (*authState, []byte, error) {
	if trailer.AuthType == pdu.AuthTypeGSSKerberos {
		return d.startKerberosConnect(trailer, token)
	}
	if trailer.AuthType == pdu.AuthTypeGSSNegotiate && d.kerberos != nil {
		init, err := spnego.ParseNegTokenInit(token)
		if err != nil {
			return nil, nil, err
		}
		if len(init.MechTypes) != 0 && (init.MechTypes[0].Equal(spnego.KerberosOID) || init.MechTypes[0].Equal(spnego.MSKerberosOID)) {
			return d.startSPNEGOKerberos(trailer, init, packetFlags)
		}
	}
	if d.ntlm == nil {
		return nil, nil, fmt.Errorf("this endpoint accepts no authenticated bind")
	}
	if trailer.AuthType != pdu.AuthTypeNTLMSSP && trailer.AuthType != pdu.AuthTypeGSSNegotiate {
		return nil, nil, fmt.Errorf("auth_type %d is not supported", trailer.AuthType)
	}
	// The call level (3) is refused rather than given connect-level treatment:
	// a client asking for it expects every call protected, and the in-repo
	// client promotes it to the packet level for the same reason.
	if trailer.AuthLevel != pdu.AuthLevelConnect && (trailer.AuthLevel < pdu.AuthLevelPkt || trailer.AuthLevel > pdu.AuthLevelPktPrivacy) {
		return nil, nil, fmt.Errorf("auth_level %d is not supported", trailer.AuthLevel)
	}
	acceptor := spnego.NewAcceptContext(d.ntlm.TargetName, d.ntlm.TargetType, d.ntlm.TargetInfo)
	acceptor.CredentialLookup = d.ntlm.CredentialLookup
	state := &authState{
		authType:  trailer.AuthType,
		authLevel: trailer.AuthLevel,
		contextID: trailer.AuthContextID,
		acceptor:  acceptor,
	}
	if trailer.AuthType == pdu.AuthTypeGSSNegotiate {
		if !d.ntlm.AllowSPNEGONTLM || d.ntlm.CredentialLookup == nil {
			return nil, nil, fmt.Errorf("this endpoint does not accept NTLM through SPNEGO")
		}
		challengeToken, err := state.startSPNEGONTLM(token)
		return state, challengeToken, err
	}
	// A relay installs its ChallengeProvider (and its own CredentialLookup) here, so
	// the CHALLENGE returned below is sourced from the upstream target rather than
	// generated locally.
	if d.onAcceptContext != nil {
		d.onAcceptContext(acceptor)
	}
	if _, err := acceptor.AcceptNegotiateToken(token); err != nil {
		return nil, nil, err
	}
	// auth_type 10 carries bare NTLMSSP messages, so the CHALLENGE goes back
	// without the SPNEGO wrapping AcceptNegotiateToken returns.
	return state, acceptor.ChallengeMessageBytes, nil
}

// handleAuth3 completes an authenticated bind with the client's AUTHENTICATE.
// An AUTH3 is never answered. One that fails verification leaves the
// association unauthenticated, so every request on it is faulted.
func (a *Association) handleAuth3(request []byte) ([]byte, error) {
	auth3 := &pdu.Auth3{}
	if _, err := auth3.Unmarshal(request); err != nil {
		logger.Debugf("rpcserver: an AUTH3 PDU would not decode: %v", err)
		return nil, nil
	}

	a.mutex.Lock()
	defer a.mutex.Unlock()
	state := a.auth
	if state == nil || state.established || state.authType != pdu.AuthTypeNTLMSSP {
		logger.Debugf("rpcserver: an AUTH3 with no authenticated bind pending")
		return nil, nil
	}
	if auth3.SecTrailer.AuthType != state.authType || auth3.SecTrailer.AuthContextID != state.contextID {
		logger.Debugf("rpcserver: an AUTH3 for another security context")
		return nil, nil
	}
	if err := state.acceptor.AcceptAuthenticateToken(auth3.AuthValue); err != nil {
		logger.Debugf("rpcserver: the AUTH3 token was refused: %v", err)
		return nil, nil
	}
	if err := state.acceptor.Verify(); err != nil {
		domain, user, _ := state.acceptor.Identity()
		logger.Debugf("rpcserver: NTLM authentication of %s\\%s failed: %v", domain, user, err)
		return nil, nil
	}
	negotiated := state.acceptor.Authenticate.NegotiateFlags
	// Sealing with a 40- or 56-bit key is refused, as Windows does by default.
	if state.authLevel == pdu.AuthLevelPktPrivacy && !negotiated.HasFlag(flags.NTLMSSP_NEGOTIATE_128) {
		logger.Debugf("rpcserver: refusing privacy-level authentication without 128-bit keys")
		return nil, nil
	}
	sec, err := security.NewAcceptorContext(state.acceptor.SessionKey, negotiated)
	if err != nil {
		logger.Debugf("rpcserver: no security context for the session: %v", err)
		return nil, nil
	}
	state.sec, state.established = sec, true
	return nil, nil
}

// unprotectRequest verifies (and, at the privacy level, decrypts) one request
// fragment and returns its plaintext stub without the auth padding. The
// signature covers the whole PDU up to the auth_value, computed over the
// plaintext stub, the same rule the client signs requests by.
func (s *authState) unprotectRequest(fragment []byte, header *pdu.Header, objectUUID bool) ([]byte, error) {
	trailer, authValue, err := pdu.ExtractAuthVerifier(fragment)
	if err != nil {
		return nil, err
	}
	if trailer == nil {
		return nil, fmt.Errorf("the request carries no auth verifier")
	}
	if trailer.AuthType != s.authType || trailer.AuthLevel != s.authLevel || trailer.AuthContextID != s.contextID {
		return nil, fmt.Errorf("the request's sec_trailer does not match the bound security context")
	}
	kerberosPrivacy := s.kerberos != nil && s.authLevel == pdu.AuthLevelPktPrivacy
	if want := s.authValueLength(); !kerberosPrivacy && len(authValue) != want {
		return nil, fmt.Errorf("auth_length %d, want %d", len(authValue), want)
	}

	fragLength := int(header.FragLength)
	authLength := int(header.AuthLength)
	stubStart := pdu.HeaderSize + 8
	if objectUUID {
		stubStart += 16
	}
	stubEnd := fragLength - authLength - pdu.SecTrailerSize
	if fragLength > len(fragment) || stubEnd < stubStart {
		return nil, fmt.Errorf("authenticated request stub bounds invalid")
	}
	stubLength := stubEnd - stubStart - int(trailer.AuthPadLength)
	if stubLength < 0 {
		return nil, fmt.Errorf("auth_pad_length %d exceeds the stub", trailer.AuthPadLength)
	}
	if s.kerberos != nil {
		if kerberosPrivacy {
			plain, err := s.kerberos.UnsealWithSignOnly(fragment[:stubStart], fragment[stubStart:stubEnd], fragment[stubEnd:fragLength-authLength], authValue)
			if err != nil {
				return nil, err
			}
			return plain[:stubLength], nil
		}
		if err := s.kerberos.VerifyMIC(fragment[:fragLength-authLength], authValue); err != nil {
			return nil, err
		}
		return append([]byte(nil), fragment[stubStart:stubStart+stubLength]...), nil
	}

	// Work on a copy so the caller's buffer is left alone; the stub is a
	// sub-slice of the signed region, so decrypting it in place updates both.
	buffer := append([]byte(nil), fragment[:fragLength-authLength]...)
	stub := buffer[stubStart:stubEnd]
	if s.authLevel == pdu.AuthLevelPktPrivacy {
		s.sec.DecryptInbound(stub)
	}
	var signature [security.SignatureSize]byte
	copy(signature[:], authValue)
	if err := s.sec.VerifySignature(buffer, signature); err != nil {
		return nil, err
	}
	return append([]byte(nil), stub[:stubLength]...), nil
}

// stripConnectVerifier checks the request against the bound security context
// and protection level, then removes the verifier padding from the stub.
func (s *authState) stripConnectVerifier(fragment, stub []byte) ([]byte, error) {
	trailer, _, err := pdu.ExtractAuthVerifier(fragment)
	if err != nil {
		return nil, err
	}
	if trailer.AuthType != s.authType || trailer.AuthLevel != s.authLevel || trailer.AuthContextID != s.contextID {
		return nil, fmt.Errorf("the request's sec_trailer does not match the bound security context")
	}
	if int(trailer.AuthPadLength) > len(stub) {
		return nil, fmt.Errorf("auth_pad_length %d exceeds the stub", trailer.AuthPadLength)
	}
	return stub[:len(stub)-int(trailer.AuthPadLength)], nil
}

// secTrailerAlign is the boundary the sec_trailer is padded to, measured from
// the start of the stub.
const secTrailerAlign = 16

// protectResponse frames one response fragment with an auth verifier: the stub
// is padded so the sec_trailer is 16-byte aligned, the PDU is signed, and at the
// privacy level the padded stub is encrypted.
func (s *authState) protectResponse(header pdu.Header, allocHint uint32, contextID uint16, stub []byte) ([]byte, error) {
	pad := (secTrailerAlign - len(stub)%secTrailerAlign) % secTrailerAlign
	padded := make([]byte, len(stub)+pad)
	copy(padded, stub)

	body := make([]byte, 8)
	binary.LittleEndian.PutUint32(body[0:4], allocHint)
	binary.LittleEndian.PutUint16(body[4:6], contextID)

	trailer := pdu.SecTrailer{AuthType: s.authType, AuthLevel: s.authLevel, AuthPadLength: uint8(pad), AuthContextID: s.contextID}
	header.PacketType = pdu.PacketTypeResponse
	header.AuthLength = uint16(s.authValueLength())
	header.FragLength = uint16(pdu.HeaderSize + len(body) + len(padded) + pdu.SecTrailerSize + int(header.AuthLength))
	encodedHeader, err := header.Marshal()
	if err != nil {
		return nil, err
	}

	signed := make([]byte, 0, int(header.FragLength))
	signed = append(signed, encodedHeader...)
	signed = append(signed, body...)
	signed = append(signed, padded...)
	signed = append(signed, trailer.Marshal()...)

	if s.kerberos != nil {
		if s.authLevel == pdu.AuthLevelPktPrivacy {
			stubStart := len(encodedHeader) + len(body)
			stubEnd := stubStart + len(padded)
			sealed, verifier, err := s.kerberos.SealWithSignOnly(signed[:stubStart], padded, signed[stubEnd:])
			if err != nil {
				return nil, err
			}
			copy(signed[stubStart:stubEnd], sealed)
			return append(signed, verifier...), nil
		}
		mic, err := s.kerberos.MakeMIC(signed)
		if err != nil {
			return nil, err
		}
		return append(signed, mic...), nil
	}

	onWire, signature := padded, [security.SignatureSize]byte{}
	if s.authLevel == pdu.AuthLevelPktPrivacy {
		onWire, signature = s.sec.SealWith(signed, padded)
	} else {
		signature = s.sec.Sign(signed)
	}

	out := make([]byte, 0, int(header.FragLength))
	out = append(out, encodedHeader...)
	out = append(out, body...)
	out = append(out, onWire...)
	out = append(out, trailer.Marshal()...)
	out = append(out, signature[:]...)
	return out, nil
}

func (s *authState) authValueLength() int {
	if s.kerberos != nil {
		if s.authLevel == pdu.AuthLevelPktPrivacy {
			return s.kerberos.SignOnlyWrapTokenLen()
		}
		return s.kerberos.MICTokenLen()
	}
	return security.SignatureSize
}

// authOverhead bounds the verifier and padding added to a response fragment.
func (s *authState) authOverhead() int {
	return secTrailerAlign - 1 + pdu.SecTrailerSize + s.authValueLength()
}
