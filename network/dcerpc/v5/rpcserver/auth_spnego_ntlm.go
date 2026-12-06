package rpcserver

import (
	"fmt"
	"slices"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

func (s *authState) startSPNEGONTLM(token []byte) ([]byte, error) {
	init, err := spnego.ParseNegTokenInit(token)
	if err != nil {
		return nil, err
	}
	selected := slices.IndexFunc(init.MechTypes, spnego.NtlmOID.Equal)
	if selected < 0 {
		return nil, fmt.Errorf("SPNEGO did not offer NTLM")
	}
	if selected == 0 && len(init.MechToken) != 0 {
		return s.acceptor.AcceptNegotiateToken(token)
	}

	s.offeredMechanisms = init.MechTypes
	reply, err := spnego.NewNegTokenResp(spnego.NegStateRequestMIC, spnego.NtlmOID, nil).Marshal()
	if err != nil {
		return nil, err
	}
	return (&spnego.SecurityBlob{Data: reply}).Marshal()
}

func (a *Association) continueSPNEGONTLM(trailer *pdu.SecTrailer, token []byte) (*authState, []byte, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	state := a.auth
	if state == nil || state.authType != pdu.AuthTypeGSSNegotiate || state.established ||
		trailer.AuthType != state.authType || trailer.AuthLevel != state.authLevel || trailer.AuthContextID != state.contextID {
		return nil, nil, fmt.Errorf("SPNEGO continuation does not match a pending security context")
	}
	reply, err := state.nextSPNEGONTLM(token)
	return state, reply, err
}

func (s *authState) nextSPNEGONTLM(token []byte) ([]byte, error) {
	var wrapper spnego.SecurityBlob
	if n, err := wrapper.Unmarshal(token); err != nil || n != len(token) {
		return nil, fmt.Errorf("invalid SPNEGO continuation wrapper")
	}
	var reply spnego.NegTokenResp
	if n, err := reply.Unmarshal(wrapper.Data); err != nil || n != len(wrapper.Data) || reply.NegState == spnego.NegStateReject ||
		len(reply.SupportedMech) != 0 || len(reply.ResponseToken) == 0 {
		return nil, fmt.Errorf("invalid SPNEGO continuation token")
	}

	if s.offeredMechanisms != nil {
		challenge, err := s.acceptor.ContinueNegotiateToken(token, s.offeredMechanisms)
		if err != nil {
			return nil, err
		}
		s.offeredMechanisms = nil
		return challenge, nil
	}
	if err := s.acceptor.AcceptAuthenticateToken(token); err != nil {
		return nil, err
	}
	if err := s.acceptor.Verify(); err != nil {
		return nil, err
	}

	negotiated := s.acceptor.Authenticate.NegotiateFlags & s.acceptor.Challenge.NegotiateFlags
	if s.protectsMessages() && !negotiated.HasFlag(flags.NTLMSSP_NEGOTIATE_SIGN) {
		return nil, fmt.Errorf("SPNEGO did not negotiate NTLM signing")
	}
	const privacyFlags = flags.NTLMSSP_NEGOTIATE_128 | flags.NTLMSSP_NEGOTIATE_SEAL
	if s.authLevel == pdu.AuthLevelPktPrivacy && negotiated&privacyFlags != privacyFlags {
		return nil, fmt.Errorf("SPNEGO did not negotiate 128-bit NTLM sealing")
	}
	newContext := security.NewAcceptorContext
	if len(reply.MechListMIC) != 0 {
		newContext = security.NewAcceptorContextAfterMechListMIC
	}
	sec, err := newContext(s.acceptor.SessionKey, negotiated)
	if err != nil {
		return nil, err
	}
	completion, err := s.acceptor.CompletionToken()
	if err != nil {
		return nil, err
	}
	s.sec, s.established = sec, true
	return completion, nil
}
