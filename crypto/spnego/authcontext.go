package spnego

import (
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/encoding/utf16"
)

// AuthType represents the authentication type
type AuthType int

const (
	AuthTypeNTLM AuthType = iota
	AuthTypeKerberos
)

// AuthContext holds the state for an authentication session
type AuthContext struct {
	Type        AuthType
	Domain      string
	Username    string
	Password    string
	Workstation string
	UseUnicode  bool

	// NTHash is the hex-encoded (32 hex chars) NT hash used for pass-the-hash. When set,
	// the NTLM AUTHENTICATE is computed from this hash instead of Password, so a caller
	// can authenticate with only the NT hash. Empty means authenticate with Password.
	NTHash string

	// TargetName is the SPN of the service, e.g. "cifs/fs01.corp.local", that the
	// NTLM AUTHENTICATE asserts in MsvAvTargetName. Empty selects
	// "cifs/<DnsComputerName>" when the server's CHALLENGE carries a DNS
	// computer name, and sends no MsvAvTargetName otherwise.
	TargetName string

	// ChannelBindings is the gss_channel_bindings_struct application data, e.g. an
	// RFC 5929 "tls-server-end-point:" token, the NTLM AUTHENTICATE is bound to
	// through MsvAvChannelBindings. Nil sends the all-zero value of a client with
	// no bindings.
	ChannelBindings []byte

	// NTLM specific fields
	NTLMChallenge *challenge.ChallengeMessage

	// OmitNTLMNegotiateIdentity leaves DomainName and Workstation empty in the
	// NTLM NEGOTIATE. The account identity is still sent in AUTHENTICATE.
	OmitNTLMNegotiateIdentity bool

	// NegotiateMessageBytes retains the raw NTLM NEGOTIATE_MESSAGE that was sent,
	// so the AUTHENTICATE MIC can be computed over NEGOTIATE||CHALLENGE||AUTHENTICATE.
	NegotiateMessageBytes []byte

	// MechListDER retains the DER-encoded MechTypeList advertised in the
	// NegTokenInit. The SPNEGO mechListMIC is computed over exactly these bytes
	// (RFC 4178 section 5), so they must be the ones that went on the wire rather
	// than a re-encoding of the same list.
	MechListDER []byte

	// authenticateFlags are the flags carried by the AUTHENTICATE message, which
	// key the per-message security context a mechListMIC is taken under. They are
	// the negotiated flags, not those the client asked for.
	authenticateFlags flags.NegotiateFlags

	// SessionKey is the session key derived during the most recent successful
	// CreateAuthenticateTokenFromChallengeToken call. It is not transmitted on the
	// wire; callers use it as the MAC key for SMB message signing. It is nil until
	// authentication has produced a key (and for auth paths that do not derive one).
	SessionKey []byte

	// Kerberos supplies the GSS-API tokens when Type is AuthTypeKerberos. It is set
	// by the consumer (SMB/DCE-RPC) so crypto/spnego needs no dependency on the
	// Kerberos implementation (dependency inversion).
	Kerberos KerberosProvider
}

// KerberosProvider produces and verifies the Kerberos GSS-API tokens exchanged
// inside SPNEGO. A consumer backs it with the native Kerberos stack and assigns
// it to AuthContext.Kerberos.
type KerberosProvider interface {
	// InitToken returns the initial GSS-API token (a KRB_AP_REQ) to carry in the
	// SPNEGO NegTokenInit mechToken.
	InitToken() ([]byte, error)
	// AcceptResponseToken verifies the server's response token (a KRB_AP_REP for
	// mutual authentication). An empty token is accepted as a no-op.
	AcceptResponseToken(token []byte) error
	// SessionKey returns the established context key used for message
	// signing/sealing after the exchange completes.
	SessionKey() []byte
}

// NTLMFlags returns the flags carried by the last NTLM AUTHENTICATE message.
// Call it after CreateAuthenticateTokenFromChallengeToken succeeds.
func (ctx *AuthContext) NTLMFlags() flags.NegotiateFlags {
	return ctx.authenticateFlags
}

// GetSessionKey returns the session key derived during authentication, or nil if
// none has been derived yet.
//
// Returns:
//   - []byte: The session key (MAC key for SMB signing), or nil
func (ctx *AuthContext) GetSessionKey() []byte {
	return ctx.SessionKey
}

// IsAnonymous reports whether the context authenticated anonymously: its NTLM
// AUTHENTICATE carried no credential and asserted NTLMSSP_NEGOTIATE_ANONYMOUS.
// The session key of such a context is not derived from a secret, so callers
// must not use it to sign or verify messages.
func (ctx *AuthContext) IsAnonymous() bool {
	return ctx.authenticateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_ANONYMOUS)
}

// NewAuthContext creates a new authentication context
// Parameters:
//   - authType: The type of authentication to use (NTLM or Kerberos)
//   - domain: The domain name for authentication
//   - username: The username to authenticate with
//   - password: The password for authentication
//   - workstation: The name of the client workstation
//   - useUnicode: Whether to use Unicode encoding
//
// Returns:
//   - *AuthContext: A new authentication context initialized with the provided parameters
func NewAuthContext(authType AuthType, domain, username, password, workstation string, useUnicode bool) *AuthContext {
	return &AuthContext{
		Type:        authType,
		Domain:      domain,
		Username:    username,
		Password:    password,
		Workstation: workstation,
		UseUnicode:  useUnicode,
	}
}

// PrepareSessionSetupRequest prepares the SMB session setup request with SPNEGO token
// Parameters:
//   - token: The SPNEGO token bytes to prepare
//   - useUnicode: Whether to encode the token in UTF-16LE
//
// Returns:
//   - []byte: The prepared token, encoded in UTF-16LE if useUnicode is true
func PrepareSessionSetupRequest(token []byte, useUnicode bool) []byte {
	if useUnicode {
		return utf16.EncodeUTF16LE(string(token))
	} else {
		return token
	}
}

// GetAuthType returns the authentication type
// Returns:
//   - AuthType: The authentication type (NTLM or Kerberos) for this context
func (ctx *AuthContext) GetAuthType() AuthType {
	return ctx.Type
}

// SetAuthType sets the authentication type
// Parameters:
//   - authType: The authentication type (NTLM or Kerberos) to set
func (ctx *AuthContext) SetAuthType(authType AuthType) {
	ctx.Type = authType
}
