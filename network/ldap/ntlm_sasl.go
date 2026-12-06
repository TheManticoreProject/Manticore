package ldap

import (
	"encoding/asn1"
	"fmt"
	"io"
	"net"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
)

func (s *Session) connectProtectedNTLM() (bool, error) {
	conn, _, err := s.dialTransport()
	if err != nil {
		return false, err
	}
	cipher, err := s.bindProtectedNTLM(conn)
	if err != nil {
		conn.Close()
		return false, fmt.Errorf("LDAP NTLM SASL bind: %w", err)
	}

	// Start at the SASL frame boundary immediately after the final BindResponse.
	// No LDAP reader has read from this connection yet.
	sc := &saslConn{Conn: conn, cipher: cipher}
	sc.active.Store(true)
	s.connection = ldap.NewConn(sc, false)
	s.connection.Start()
	return true, nil
}

func (s *Session) bindProtectedNTLM(conn net.Conn) (*ntlmSASLCipher, error) {
	if err := conn.SetDeadline(time.Now().Add(ldap.DefaultTimeout)); err != nil {
		return nil, err
	}
	seal := s.ntlmLayer == saslLayerConfidentiality
	required := flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY | flags.NTLMSSP_NEGOTIATE_SIGN
	if seal {
		required |= flags.NTLMSSP_NEGOTIATE_SEAL
	}
	ctx := spnego.NewAuthContext(spnego.AuthTypeNTLM, s.credentials.GetDomain(),
		s.credentials.GetUsername(), s.credentials.GetPassword(), "", true)
	if s.credentials.CanPassTheHash() {
		ctx.NTHash = s.credentials.GetNTHash()
	}
	offer := ldapNTLMNegotiateFlags | required | flags.NTLMSSP_NEGOTIATE_KEY_EXCH
	token, err := ctx.CreateNegotiateToken(offer, nil)
	if err != nil {
		return nil, err
	}
	token, err = exchangeNTLMSASLBind(conn, 1, token, ldap.LDAPResultSaslBindInProgress)
	if err != nil {
		return nil, err
	}
	response, err := readNTLMSPNEGOResponse(token)
	if err != nil {
		return nil, err
	}
	if !response.SupportedMech.Equal(spnego.NtlmOID) ||
		(response.NegState != spnego.NegStateAcceptIncomplete && response.NegState != spnego.NegStateRequestMIC) {
		return nil, fmt.Errorf("server did not select NTLMv2 for SASL")
	}
	challenge := &challenge.ChallengeMessage{}
	if _, err := challenge.Unmarshal(response.ResponseToken); err != nil {
		return nil, fmt.Errorf("invalid NTLM challenge: %w", err)
	}
	if challenge.NegotiateFlags&required != required {
		return nil, fmt.Errorf("server declined required NTLM protection")
	}
	// Use the same LDAP service name selection as the existing NTLM bind.
	negotiator := &nativeNTLMNegotiator{spnHost: s.kerberosSPNHostname()}
	ctx.TargetName = negotiator.targetName(challenge)
	token, err = ctx.CreateAuthenticateTokenFromChallengeToken(token)
	if err != nil {
		return nil, err
	}
	if ctx.NTLMFlags()&required != required {
		return nil, fmt.Errorf("required NTLM protection was not negotiated")
	}
	token, err = exchangeNTLMSASLBind(conn, 2, token, ldap.LDAPResultSuccess)
	if err != nil {
		return nil, err
	}
	response, err = readNTLMSPNEGOResponse(token)
	if err != nil {
		return nil, err
	}
	if response.NegState != spnego.NegStateAcceptCompleted ||
		(len(response.SupportedMech) != 0 && !response.SupportedMech.Equal(spnego.NtlmOID)) ||
		len(response.ResponseToken) != 0 {
		return nil, fmt.Errorf("server did not complete NTLM SASL authentication")
	}
	if len(response.MechListMIC) == 0 {
		return nil, fmt.Errorf("server omitted NTLM SPNEGO mechListMIC")
	}
	if err := ctx.VerifyServerMechListMIC(token); err != nil {
		return nil, err
	}
	protector, err := security.NewContextAfterMechListMIC(ctx.GetSessionKey(), ctx.NTLMFlags())
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return &ntlmSASLCipher{ctx: protector}, nil
}

func readNTLMSPNEGOResponse(token []byte) (*spnego.NegTokenResp, error) {
	const invalidResponse = "invalid NTLM SPNEGO response"
	var wrapper, sequence asn1.RawValue
	if rest, err := asn1.Unmarshal(token, &wrapper); err != nil || len(rest) != 0 ||
		wrapper.Class != asn1.ClassContextSpecific || wrapper.Tag != 1 || !wrapper.IsCompound {
		return nil, fmt.Errorf("%s envelope", invalidResponse)
	}
	if rest, err := asn1.Unmarshal(wrapper.Bytes, &sequence); err != nil || len(rest) != 0 ||
		sequence.Class != asn1.ClassUniversal || sequence.Tag != asn1.TagSequence || !sequence.IsCompound {
		return nil, fmt.Errorf("%s sequence", invalidResponse)
	}
	var state asn1.Enumerated
	var response spnego.NegTokenResp
	fields := []any{&state, &response.SupportedMech, &response.ResponseToken, &response.MechListMIC}
	lastTag := -1
	for remaining := sequence.Bytes; len(remaining) != 0; {
		var field asn1.RawValue
		rest, err := asn1.Unmarshal(remaining, &field)
		if err != nil {
			return nil, fmt.Errorf("%s field: %w", invalidResponse, err)
		}
		remaining = rest
		// RFC 4178 section 6 requires ignoring unknown extension fields.
		if field.Class != asn1.ClassContextSpecific || field.Tag >= len(fields) {
			continue
		}
		if !field.IsCompound || field.Tag <= lastTag || (lastTag < 0 && field.Tag != 0) {
			return nil, fmt.Errorf("%s fields", invalidResponse)
		}
		if trailing, err := asn1.Unmarshal(field.Bytes, fields[field.Tag]); err != nil || len(trailing) != 0 {
			return nil, fmt.Errorf("%s field [%d]", invalidResponse, field.Tag)
		}
		lastTag = field.Tag
	}
	if lastTag < 0 || state < asn1.Enumerated(spnego.NegStateAcceptCompleted) ||
		state > asn1.Enumerated(spnego.NegStateRequestMIC) {
		return nil, fmt.Errorf("%s negotiation state", invalidResponse)
	}
	response.NegState = spnego.NegState(state)
	return &response, nil
}

func exchangeNTLMSASLBind(conn net.Conn, id int64, token []byte, expectedCode uint16) ([]byte, error) {
	message := ber.NewSequence("LDAPMessage")
	message.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, "messageID"))
	bind := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationBindRequest, nil, "BindRequest")
	bind.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, 3, "version"))
	bind.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "name"))
	sasl := ber.Encode(ber.ClassContext, ber.TypeConstructed, 3, nil, "sasl")
	sasl.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "GSS-SPNEGO", "mechanism"))
	sasl.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, string(token), "credentials"))
	bind.AppendChild(sasl)
	message.AppendChild(bind)
	wire := message.Bytes()
	n, err := conn.Write(wire)
	if err != nil {
		return nil, err
	}
	if n != len(wire) {
		return nil, io.ErrShortWrite
	}

	const maxBindReply = 128 * 1024
	reply, err := readLDAPResponse(conn, maxBindReply)
	if err != nil {
		return nil, fmt.Errorf("read BindResponse: %w", err)
	}
	result, code, err := parseLDAPResponse(reply, id, ldap.ApplicationBindResponse, "LDAP BindResponse")
	if err != nil {
		return nil, err
	}
	if code != expectedCode {
		if code == ldap.LDAPResultSuccess || code == ldap.LDAPResultSaslBindInProgress {
			return nil, fmt.Errorf("unexpected LDAP BindResponse result code %d, want %d", code, expectedCode)
		}
		return nil, ldap.GetLDAPError(reply)
	}
	if len(result.Children) == 3 && code == ldap.LDAPResultSuccess {
		return nil, nil
	}
	cred := ber.Identifier{ClassType: ber.ClassContext, TagType: ber.TypePrimitive, Tag: 7}
	if len(result.Children) != 4 || result.Children[3].Identifier != cred || result.Children[3].Data.Len() == 0 {
		return nil, fmt.Errorf("invalid LDAP BindResponse SASL credentials")
	}
	return result.Children[3].Data.Bytes(), nil
}

type ntlmSASLCipher struct {
	ctx *security.Context
}

func (c *ntlmSASLCipher) wrap(plaintext []byte) ([]byte, error) {
	// Active Directory's LDAP NTLM framing seals the payload even when the
	// negotiated LDAP requirement is signing.
	ciphertext, signature := c.ctx.SealWith(plaintext, plaintext)
	return append(signature[:], ciphertext...), nil
}

func (c *ntlmSASLCipher) unwrap(frame []byte) ([]byte, error) {
	if len(frame) <= security.SignatureSize {
		return nil, fmt.Errorf("NTLM SASL buffer is missing its signature or payload")
	}
	payload := frame[security.SignatureSize:]
	c.ctx.DecryptInbound(payload)
	if err := c.ctx.VerifySignature(payload, [security.SignatureSize]byte(frame)); err != nil {
		return nil, err
	}
	return payload, nil
}

// GSS-SPNEGO does not exchange size limits. Use bounded chunks for outgoing
// messages, including LDAP requests that span multiple SASL buffers.
func (c *ntlmSASLCipher) maxSend() int { return 16 * 1024 }
