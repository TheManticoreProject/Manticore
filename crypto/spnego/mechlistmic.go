package spnego

import (
	"fmt"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
)

// computeMechListMIC returns the SPNEGO mechListMIC for the negotiation this
// context is completing: GSS_GetMIC over the DER-encoded MechTypeList that was
// advertised in the NegTokenInit (RFC 4178 section 5), taken under the security
// context the mechanism just established.
//
// For NTLM the MIC is an NTLMSSP_MESSAGE_SIGNATURE ([MS-NLMP] 3.4.4) produced with
// the client signing key and sequence number 0 — it is the first message protected
// on the session. When key exchange is negotiated the checksum is additionally
// encrypted with the client sealing handle, which the security context handles.
//
// It returns nil, and no error, when there is nothing to compute a MIC under: no
// session key was derived, or the mech list was never recorded. Emitting no MIC is
// what the exchange did before, and is valid whenever the peer does not require one.
func (ctx *AuthContext) computeMechListMIC(negFlg flags.NegotiateFlags) ([]byte, error) {
	if len(ctx.SessionKey) == 0 || len(ctx.MechListDER) == 0 {
		return nil, nil
	}
	// An anonymous NTLM context has no key derived from a credential, so it
	// provides no integrity to protect the mech list with; like the Windows and
	// Samba clients, send no mechListMIC.
	if negFlg.HasFlag(flags.NTLMSSP_NEGOTIATE_ANONYMOUS) {
		return nil, nil
	}
	// Without extended session security the server signs with the NTLMv1-style
	// scheme ([MS-NLMP] 3.4.4.1), which the security package does not implement.
	// Send no MIC rather than one keyed in a way the server does not use.
	if !negFlg.HasFlag(flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY) {
		return nil, nil
	}

	sec, err := security.NewContext(ctx.SessionKey, negFlg)
	if err != nil {
		return nil, fmt.Errorf("spnego: cannot key the mechListMIC: %w", err)
	}

	sig := sec.Sign(ctx.MechListDER)
	return sig[:], nil
}

// VerifyServerMechListMIC checks the mechListMIC a server returned in its final
// NegTokenResp against the mech list this client advertised.
//
// The server's MIC is taken with the server signing key over the same DER-encoded
// MechTypeList, at sequence number 0. A token carrying no mechListMIC verifies
// trivially: RFC 4178 leaves the field optional, and a server that does not require
// negotiation protection omits it.
func (ctx *AuthContext) VerifyServerMechListMIC(finalToken []byte) error {
	if len(finalToken) == 0 || len(ctx.SessionKey) == 0 || len(ctx.MechListDER) == 0 {
		return nil
	}

	resp, err := parseFinalNegTokenResp(finalToken)
	if err != nil {
		// A final token this client cannot parse is not evidence of tampering;
		// the exchange has already completed at the SMB layer.
		return nil
	}
	if len(resp.MechListMIC) == 0 {
		return nil
	}
	if len(resp.MechListMIC) != security.SignatureSize {
		return fmt.Errorf("spnego: server mechListMIC is %d bytes, want %d", len(resp.MechListMIC), security.SignatureSize)
	}

	sec, err := security.NewContext(ctx.SessionKey, ctx.authenticateFlags)
	if err != nil {
		return fmt.Errorf("spnego: cannot key the mechListMIC check: %w", err)
	}

	var sig [security.SignatureSize]byte
	copy(sig[:], resp.MechListMIC)
	if err := sec.VerifySignature(ctx.MechListDER, sig); err != nil {
		return fmt.Errorf("spnego: server mechListMIC does not verify over the advertised mech list: %w", err)
	}
	return nil
}

// verifyMechListMIC verifies the initiator's MIC and returns the acceptor's MIC
// for the completion token (RFC 4178 section 5(c)). SPNEGO has no mechanism list
// in raw NTLM exchanges.
func (ctx *AcceptContext) verifyMechListMIC(sessionKey []byte) ([]byte, error) {
	mic := initiatorMechListMIC(ctx.RawAuthenticateToken)
	if mic == nil {
		if ctx.fallbackMechList != nil && ctx.Challenge.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_SIGN|flags.NTLMSSP_NEGOTIATE_SEAL) {
			return nil, fmt.Errorf("spnego: initiator mechListMIC is required after mechanism fallback")
		}
		return nil, nil
	}
	mechList := ctx.fallbackMechList
	if mechList == nil {
		init, err := ParseNegTokenInit(ctx.RawNegotiateToken)
		if err != nil || len(init.MechTypes) == 0 {
			return nil, nil
		}
		mechList, err = MarshalMechTypeList(init.MechTypes)
		if err != nil {
			return nil, err
		}
	}
	if len(mic) != security.SignatureSize {
		return nil, fmt.Errorf("spnego: initiator mechListMIC is %d bytes, want %d", len(mic), security.SignatureSize)
	}

	sec, err := security.NewAcceptorContext(sessionKey, ctx.Authenticate.NegotiateFlags)
	if err != nil {
		return nil, fmt.Errorf("spnego: cannot key the mechListMIC check: %w", err)
	}

	var sig [security.SignatureSize]byte
	copy(sig[:], mic)
	if err := sec.VerifySignature(mechList, sig); err != nil {
		return nil, fmt.Errorf("spnego: initiator mechListMIC did not verify: %w", err)
	}
	reply := sec.Sign(mechList)
	return reply[:], nil
}

// initiatorMechListMIC handles the continuation framing accepted by
// extractNTLMMessage, including a GSS-wrapped response.
func initiatorMechListMIC(token []byte) []byte {
	if resp, err := parseFinalNegTokenResp(token); err == nil {
		return resp.MechListMIC
	}
	inner, err := unwrapSPNEGO(token)
	if err != nil {
		return nil
	}
	var init NegTokenInit
	if err := init.Unmarshal(inner); err == nil && len(init.MechToken) != 0 {
		return init.MechTokenMIC
	}
	var resp NegTokenResp
	if _, err := resp.Unmarshal(inner); err == nil {
		return resp.MechListMIC
	}
	return nil
}

// parseFinalNegTokenResp unwraps a server's final SPNEGO token. The token may or
// may not be wrapped in a GSS-API SecurityBlob depending on the leg it arrived on.
func parseFinalNegTokenResp(token []byte) (*NegTokenResp, error) {
	resp := &NegTokenResp{}
	if _, err := resp.Unmarshal(token); err == nil {
		return resp, nil
	}

	blob := &SecurityBlob{}
	if _, err := blob.Unmarshal(token); err != nil {
		return nil, err
	}
	resp = &NegTokenResp{}
	if _, err := resp.Unmarshal(blob.Data); err != nil {
		return nil, err
	}
	return resp, nil
}
