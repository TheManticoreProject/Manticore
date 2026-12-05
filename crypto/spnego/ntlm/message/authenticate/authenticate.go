package authenticate

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rc4"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"github.com/TheManticoreProject/Manticore/crypto/ntlmv2"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/avpair"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/datafields"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/header"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/types"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
	"github.com/TheManticoreProject/Manticore/encoding/utf16"
)

// AuthenticateMessage is the third message in NTLM authentication
// Source: https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-nlmp/033d32cc-88f9-4483-9bf2-b273055038ce
type AuthenticateMessage struct {
	header.Header

	// LmChallengeResponseFields (8 bytes): A field containing LmChallengeResponse information.
	LmChallengeResponseFields datafields.DataFields

	// NtChallengeResponseFields (8 bytes): A field containing NtChallengeResponse information.
	NtChallengeResponseFields datafields.DataFields

	// DomainNameFields (8 bytes): A field containing DomainName information.
	DomainNameFields datafields.DataFields

	// UserNameFields (8 bytes): A field containing UserName information.
	UserNameFields datafields.DataFields

	// WorkstationFields (8 bytes): A field containing Workstation information.
	WorkstationFields datafields.DataFields

	// EncryptedRandomSessionKeyFields (8 bytes): A field containing EncryptedRandomSessionKey information.
	EncryptedRandomSessionKeyFields datafields.DataFields

	// NegotiateFlags (4 bytes): In connectionless mode, a NEGOTIATE structure that contains a set of flags (section 2.2.2.5) and represents the conclusion of negotiation—the choices the client has made from the options the server offered in the CHALLENGE_MESSAGE. In connection-oriented mode, a NEGOTIATE structure (section 2.2.2.5) that contains the set of bit flags negotiated in the previous messages.
	NegotiateFlags flags.NegotiateFlags

	// Version (8 bytes): A VERSION structure (section 2.2.2.10) that SHOULD be populated only when the NTLMSSP_NEGOTIATE_VERSION flag is set in the NegotiateFlags field; otherwise, it MUST be set to all zero. This structure is used for debugging purposes only. In normal protocol messages, it is ignored and does not affect the NTLM message processing.
	Version *version.Version

	// IncludeZeroVersion reserves an eight-byte zero Version slot on the wire
	// when NTLMSSP_NEGOTIATE_VERSION is clear.
	IncludeZeroVersion bool

	// MIC (16 bytes): The message integrity for the NTLM NEGOTIATE_MESSAGE, CHALLENGE_MESSAGE, and AUTHENTICATE_MESSAGE.
	MIC [16]byte

	// NeedsMIC indicates that the server's CHALLENGE carried an MsvAvTimestamp, so
	// the client MUST provide a MIC (MS-NLMP 3.1.5.1.2). When set, the AV_PAIRs in
	// the NtChallengeResponse also carry MsvAvFlags with the MIC-present bit.
	NeedsMIC bool

	// MICOffset is the byte offset the MIC was read from, set by Unmarshal when a
	// MIC was present. A verifier needs it to zero the field in the bytes as
	// received: re-marshalling to recompute the digest would only reproduce the
	// original if this implementation encodes the message identically to whoever
	// sent it, which is not something a verifier can assume.
	MICOffset int

	// Payload section

	// LmChallengeResponse (16 bytes): A payload containing LmChallengeResponse data.
	LmChallengeResponse []byte

	// NtChallengeResponse (16 bytes): A field containing NtChallengeResponse data.
	NtChallengeResponse []byte

	// DomainName (variable): A field containing DomainName data.
	DomainName []byte

	// UserName (variable): A field containing UserName data.
	UserName []byte

	// Workstation (variable): A field containing Workstation data.
	Workstation []byte

	// EncryptedRandomSessionKey (variable): A field containing EncryptedRandomSessionKey data.
	EncryptedRandomSessionKey []byte

	// SessionKey (16 bytes): The exported session key derived during authentication.
	// This is not transmitted on the wire; it is retained so callers (e.g. SMB message
	// signing) can use it as the MAC key. When no key exchange is negotiated it equals
	// the NTLMv2 SessionBaseKey.
	SessionKey []byte
}

// CreateAuthenticateMessage creates an NTLM AUTHENTICATE message from a cleartext
// password, using NTLMv2. An empty username and password request anonymous
// authentication (see CreateAnonymousAuthenticateMessage).
//
// NTLMv2 is used whether or not the server's CHALLENGE offers
// NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY: the NTLMv2 response does not depend
// on that flag ([MS-NLMP] 3.3.2), and Windows clients at the default
// LmCompatibilityLevel send it regardless. Falling back to NTLMv1 would let any
// server obtain a crackable NTLMv1 and LM response by clearing the bit, while the
// AUTHENTICATE still asserted extended session security and key exchange with no
// session key behind them.
func CreateAuthenticateMessage(challenge *challenge.ChallengeMessage, username, password, domain, workstation string) (*AuthenticateMessage, error) {
	return CreateAuthenticateMessageWithOptions(challenge, username, password, domain, workstation, targetinfo.BlobOptions{})
}

// CreateAuthenticateMessageWithOptions is CreateAuthenticateMessage with the target
// SPN and channel bindings the NTLMv2 blob asserts taken from opts (see
// targetinfo.BlobOptions). An anonymous AUTHENTICATE carries no blob, so opts do not
// apply to it.
func CreateAuthenticateMessageWithOptions(challenge *challenge.ChallengeMessage, username, password, domain, workstation string, opts targetinfo.BlobOptions) (*AuthenticateMessage, error) {
	if username == "" && password == "" {
		return CreateAnonymousAuthenticateMessage(challenge, domain, workstation)
	}
	if err := validateBlobOptions(opts); err != nil {
		return nil, err
	}

	clientChallenge := [8]byte{}
	if _, err := rand.Read(clientChallenge[:]); err != nil {
		return nil, err
	}
	v2, err := ntlmv2.NewNTLMv2CtxWithPassword(domain, username, password, challenge.ServerChallenge, clientChallenge)
	if err != nil {
		return nil, err
	}
	return newAuthenticateMessage(challenge, username, domain, workstation, v2, opts)
}

// CreateAuthenticateMessageWithNTHash creates an NTLM AUTHENTICATE message from an NT
// hash instead of a cleartext password (pass-the-hash), using NTLMv2. As with
// CreateAuthenticateMessage, the NTLMv2 response and its session key do not depend on
// the server offering NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY ([MS-NLMP] 3.3.2),
// so a CHALLENGE without it is answered the same way.
func CreateAuthenticateMessageWithNTHash(challenge *challenge.ChallengeMessage, username string, ntHash [16]byte, domain, workstation string) (*AuthenticateMessage, error) {
	return CreateAuthenticateMessageWithNTHashAndOptions(challenge, username, ntHash, domain, workstation, targetinfo.BlobOptions{})
}

// CreateAuthenticateMessageWithNTHashAndOptions is CreateAuthenticateMessageWithNTHash
// with the target SPN and channel bindings the NTLMv2 blob asserts taken from opts
// (see targetinfo.BlobOptions).
func CreateAuthenticateMessageWithNTHashAndOptions(challenge *challenge.ChallengeMessage, username string, ntHash [16]byte, domain, workstation string, opts targetinfo.BlobOptions) (*AuthenticateMessage, error) {
	if err := validateBlobOptions(opts); err != nil {
		return nil, err
	}
	clientChallenge := [8]byte{}
	if _, err := rand.Read(clientChallenge[:]); err != nil {
		return nil, err
	}
	v2, err := ntlmv2.NewNTLMv2CtxWithNTHash(domain, username, ntHash, challenge.ServerChallenge, clientChallenge)
	if err != nil {
		return nil, err
	}
	return newAuthenticateMessage(challenge, username, domain, workstation, v2, opts)
}

// validateBlobOptions rejects a target SPN whose UTF-16LE form does not fit the
// 16-bit AvLen of its AV_PAIR.
func validateBlobOptions(opts targetinfo.BlobOptions) error {
	if n := len(utf16.EncodeUTF16LE(opts.TargetName)); n > 0xFFFF {
		return fmt.Errorf("target name is %d bytes in UTF-16LE, which does not fit the 16-bit AvLen field", n)
	}
	return nil
}

// CreateAnonymousAuthenticateMessage creates the AUTHENTICATE message of an
// anonymous (null session) authentication. [MS-NLMP] 3.3.1 and 3.3.2 define it as
// the special case of ComputeResponse where User and Passwd are both empty: the
// NtChallengeResponse is empty and the LmChallengeResponse is Z(1). The
// NTLMSSP_NEGOTIATE_ANONYMOUS flag ([MS-NLMP] 2.2.2.5, J) marks the connection as
// anonymous.
//
// No credential feeds the key derivation, so the KeyExchangeKey is Z(16), as the
// Windows, Samba and impacket clients use. No MIC is sent: the MsvAvFlags that
// would announce one travel inside the NtChallengeResponse, which is empty.
func CreateAnonymousAuthenticateMessage(challenge *challenge.ChallengeMessage, domain, workstation string) (*AuthenticateMessage, error) {
	msg := AuthenticateMessage{}
	msg.NegotiateFlags = negotiatedClientFlags(challenge) | flags.NTLMSSP_NEGOTIATE_ANONYMOUS

	keyExchange := (challenge.NegotiateFlags & flags.NTLMSSP_NEGOTIATE_KEY_EXCH) != 0
	if keyExchange {
		msg.NegotiateFlags |= flags.NTLMSSP_NEGOTIATE_KEY_EXCH
	}

	setIdentityFields(&msg, challenge, domain, "", workstation)

	msg.NtChallengeResponse = []byte{}
	msg.LmChallengeResponse = []byte{0x00}

	keyExchangeKey := make([]byte, 16)
	if keyExchange {
		exportedSessionKey := make([]byte, 16)
		if _, err := rand.Read(exportedSessionKey); err != nil {
			return nil, fmt.Errorf("failed to generate an exported session key: %w", err)
		}
		wrapped, err := rc4k(keyExchangeKey, exportedSessionKey)
		if err != nil {
			return nil, err
		}
		msg.EncryptedRandomSessionKey = wrapped
		msg.SessionKey = exportedSessionKey
	} else {
		msg.EncryptedRandomSessionKey = []byte{}
		msg.SessionKey = keyExchangeKey
	}

	v := version.DefaultVersion()
	msg.Version = &v

	return &msg, nil
}

// IsAnonymous reports whether the message is an anonymous AUTHENTICATE, as built by
// CreateAnonymousAuthenticateMessage.
func (msg *AuthenticateMessage) IsAnonymous() bool {
	return msg.NegotiateFlags&flags.NTLMSSP_NEGOTIATE_ANONYMOUS != 0
}

// newAuthenticateMessage builds the AUTHENTICATE message shared by the password and
// pass-the-hash entry points, computing the NTLMv2 responses and session key from v2.
func newAuthenticateMessage(challenge *challenge.ChallengeMessage, username, domain, workstation string, v2 *ntlmv2.NTLMv2Ctx, opts targetinfo.BlobOptions) (*AuthenticateMessage, error) {
	// Create the AuthenticateMessage struct
	msg := AuthenticateMessage{}

	// The AUTHENTICATE carries the client's negotiated flags, not an echo of the
	// server's CHALLENGE flags (which include server-only bits such as the target
	// type and a server VERSION). This matches what the Windows client sends and
	// what Windows Server 2016 (signing required) accepts.
	msg.NegotiateFlags = negotiatedClientFlags(challenge)

	// Key exchange is only asserted when the server offered it, since a server that
	// sees the flag MUST then find a valid EncryptedRandomSessionKey or fail the
	// authentication outright (MS-NLMP 3.2.5.1.2).
	keyExchange := (challenge.NegotiateFlags & flags.NTLMSSP_NEGOTIATE_KEY_EXCH) != 0
	if keyExchange {
		msg.NegotiateFlags |= flags.NTLMSSP_NEGOTIATE_KEY_EXCH
	}

	setIdentityFields(&msg, challenge, domain, username, workstation)

	// Calculate the NTLMv2 responses (MS-NLMP 3.3.2)
	var err error

	// Use server's MsvAvTimestamp when present; otherwise derive current Windows FILETIME
	timestamp := targetinfo.GetTimestamp(challenge.TargetInfo)
	serverSuppliedTimestamp := len(timestamp) == 8
	if !serverSuppliedTimestamp {
		// Windows FILETIME is 100 ns ticks since 1601-01-01; convert the current
		// Unix time (seconds) to ticks and add the full 1601->1970 epoch delta
		// (116444736000000000 ticks == 11644473600 s), the same constant used
		// elsewhere in the tree (e.g. network/kerberos/v5/pac/build.go).
		windowsFiletime := uint64(time.Now().Unix())*10000000 + 116444736000000000
		timestamp = make([]byte, 8)
		binary.LittleEndian.PutUint64(timestamp, windowsFiletime)
	}

	// A MIC binds the NEGOTIATE and CHALLENGE to this AUTHENTICATE. It is emitted
	// whenever the server supplied an MsvAvTimestamp — the same condition under
	// which MS-NLMP 3.1.5.1.2 zeroes the LM response, and the signal that the
	// server is recent enough to verify one.
	msg.NeedsMIC = serverSuppliedTimestamp

	// Prepare TargetInfo for the blob: the MsvAvTargetName (SPN) AVPair and the
	// channel-bindings pair as the Windows client sends, plus the MsvAvFlags
	// MIC-present bit when a MIC will follow. All are added before the NT
	// response is computed, so they are covered by the NTProofStr as well as by
	// the MIC.
	blobTargetInfo := targetinfo.BuildBlobTargetInfoWithOptions(challenge.TargetInfo, msg.NeedsMIC, opts)

	var ntProofStr []byte
	msg.NtChallengeResponse, ntProofStr, err = v2.ComputeNTChallengeResponse(timestamp, blobTargetInfo)
	if err != nil {
		return nil, err
	}
	// When the server supplied an MsvAvTimestamp, MS-NLMP 3.1.5.1.2 requires
	// Z(24) here rather than a computed response. KXKEY for NTLMv2 derives
	// KeyExchangeKey from SessionBaseKey alone and does not consume this field
	// (MS-NLMP 3.4.5.1), so zeroing it changes no derived key.
	msg.LmChallengeResponse = v2.ComputeLMChallengeResponse(serverSuppliedTimestamp)

	// KXKEY for NTLMv2 is the SessionBaseKey itself (MS-NLMP 3.4.5.1).
	keyExchangeKey := v2.ComputeSessionBaseKey(ntProofStr)

	// With key exchange, the key that protects signing and sealing is generated
	// here and travels RC4-wrapped under the KeyExchangeKey; without it, the
	// KeyExchangeKey is used directly (MS-NLMP 3.1.5.1.2).
	if keyExchange {
		exportedSessionKey := make([]byte, 16)
		if _, err := rand.Read(exportedSessionKey); err != nil {
			return nil, fmt.Errorf("failed to generate an exported session key: %w", err)
		}
		wrapped, err := rc4k(keyExchangeKey, exportedSessionKey)
		if err != nil {
			return nil, err
		}
		msg.EncryptedRandomSessionKey = wrapped
		msg.SessionKey = exportedSessionKey
	} else {
		msg.SessionKey = keyExchangeKey
	}

	// EncryptedRandomSessionKey is only produced by key exchange above; default it
	// to empty otherwise.
	if msg.EncryptedRandomSessionKey == nil {
		msg.EncryptedRandomSessionKey = []byte{}
	}

	// Populate the Version the flag above advertises.
	v := version.DefaultVersion()
	msg.Version = &v

	return &msg, nil
}

// clientNegotiateFlags are the flags the client asserts in an AUTHENTICATE, less
// any serverOfferedFlags the server did not offer (see negotiatedClientFlags).
//
// The AUTHENTICATE carries the client's negotiated flags, not an echo of the
// server's CHALLENGE flags (which include server-only bits such as the target type
// and a server VERSION). This matches what the Windows client sends and what
// Windows Server 2016 (signing required) accepts.
const clientNegotiateFlags = flags.NTLMSSP_NEGOTIATE_UNICODE |
	flags.NTLMSSP_REQUEST_TARGET |
	flags.NTLMSSP_NEGOTIATE_SIGN |
	flags.NTLMSSP_NEGOTIATE_SEAL |
	flags.NTLMSSP_NEGOTIATE_NTLM |
	flags.NTLMSSP_NEGOTIATE_ALWAYS_SIGN |
	flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY |
	flags.NTLMSSP_NEGOTIATE_TARGET_INFO |
	flags.NTLMSSP_NEGOTIATE_128 |
	flags.NTLMSSP_NEGOTIATE_56 |
	// The Version field is physically present in the AUTHENTICATE structure
	// whether or not this flag is set ([MS-NLMP] 2.2.1.3), and the payload
	// offsets — and the position of the MIC when one is carried — follow from
	// that. Emitting it keeps the layout the one a server expects.
	flags.NTLMSSP_NEGOTIATE_VERSION

// serverOfferedFlags are the client flags that only hold for the session when the
// server's CHALLENGE also carries them: the AUTHENTICATE states the negotiated set,
// the flags both sides agreed on ([MS-NLMP] 2.2.2.5, 3.1.5.1.2). Each one selects
// how the signing and sealing keys are derived (extended session security, and the
// 128- or 56-bit sealing key strength, [MS-NLMP] 3.4.5), and the client derives its
// security context from the flags in its own AUTHENTICATE. Asserting one the server
// did not offer leaves the two sides keyed differently, so every signature fails.
const serverOfferedFlags = flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY |
	flags.NTLMSSP_NEGOTIATE_128 |
	flags.NTLMSSP_NEGOTIATE_56

// negotiatedClientFlags returns clientNegotiateFlags with the serverOfferedFlags the
// server's CHALLENGE did not carry cleared.
func negotiatedClientFlags(challenge *challenge.ChallengeMessage) flags.NegotiateFlags {
	return clientNegotiateFlags &^ (serverOfferedFlags &^ challenge.NegotiateFlags)
}

// setIdentityFields fills the DomainName, UserName and Workstation payloads in the
// character set the server's CHALLENGE selected.
//
// DomainName MUST be carried with its original case: it has to match, byte for
// byte, the domain folded into NTOWFv2 (NTLMv2 uppercases only the username, never
// the domain — MS-NLMP 3.3.2). Uppercasing it here while NTOWFv2 used the caller's
// case made the server recompute a different NTProofStr and reject any
// mixed/lower-case domain (e.g. an FQDN like "host.example.local") with
// STATUS_LOGON_FAILURE; it only worked when the domain was already upper-case or
// empty.
func setIdentityFields(msg *AuthenticateMessage, challenge *challenge.ChallengeMessage, domain, username, workstation string) {
	if (challenge.NegotiateFlags & flags.NTLMSSP_NEGOTIATE_UNICODE) != 0 {
		msg.DomainName = utf16.EncodeUTF16LE(domain)
		msg.UserName = utf16.EncodeUTF16LE(username)
		msg.Workstation = utf16.EncodeUTF16LE(strings.ToUpper(workstation))
	} else {
		msg.DomainName = []byte(domain)
		msg.UserName = []byte(username)
		msg.Workstation = []byte(strings.ToUpper(workstation))
	}
}

// rc4k applies RC4 keyed with key to data and returns the result, the RC4K
// primitive of [MS-NLMP] 6. RC4 is a stream cipher, so the output is the same
// length as the input and the operation is its own inverse.
func rc4k(key, data []byte) ([]byte, error) {
	cipher, err := rc4.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("failed to initialise RC4 for key exchange: %w", err)
	}
	out := make([]byte, len(data))
	cipher.XORKeyStream(out, data)
	return out, nil
}

// ComputeMIC computes the AUTHENTICATE_MESSAGE message integrity code and stores
// it in the MIC field (MS-NLMP 3.1.5.1.2). The MIC is
// HMAC_MD5(ExportedSessionKey, NEGOTIATE_MESSAGE || CHALLENGE_MESSAGE ||
// AUTHENTICATE_MESSAGE), where the AUTHENTICATE_MESSAGE is serialized with a
// zeroed MIC field. When no key exchange is negotiated, the exported session key
// equals the SessionBaseKey retained in msg.SessionKey.
//
// It must be called after the message is fully populated and only when NeedsMIC
// is set (the server's challenge carried an MsvAvTimestamp).
func (msg *AuthenticateMessage) ComputeMIC(negotiateMessage, challengeMessage []byte) error {
	if len(msg.SessionKey) == 0 {
		return fmt.Errorf("cannot compute NTLM MIC: no session key derived")
	}

	// Serialize with a zeroed MIC field so the hash covers a zero placeholder.
	msg.MIC = [16]byte{}
	authenticateMessage, err := msg.Marshal()
	if err != nil {
		return err
	}

	mac := hmac.New(md5.New, msg.SessionKey)
	mac.Write(negotiateMessage)
	mac.Write(challengeMessage)
	mac.Write(authenticateMessage)
	sum := mac.Sum(nil)
	copy(msg.MIC[:], sum[:16])

	return nil
}

// VerifyMIC reports whether the message integrity code carried by the message
// verifies against an exported session key, the acceptor-side counterpart of
// ComputeMIC.
//
// The digest is taken over the message as received, with only the 16 MIC bytes
// zeroed, rather than over a re-marshalling of the parsed fields: the MIC covers
// the sender's exact encoding, and any difference in how this implementation
// would lay the message out would produce a mismatch that looks identical to a
// forged MIC.
//
//	MIC = HMAC_MD5(ExportedSessionKey, NEGOTIATE || CHALLENGE || AUTHENTICATE)
//
// The comparison is constant-time.
//
// Parameters:
//   - exportedSessionKey: the key derived from the verified NT response
//   - negotiateMessage: the raw NEGOTIATE_MESSAGE of this exchange
//   - challengeMessage: the raw CHALLENGE_MESSAGE of this exchange
//   - rawAuthenticate: this message exactly as received
//
// Returns:
//   - true when the MIC verifies
func (msg *AuthenticateMessage) VerifyMIC(exportedSessionKey, negotiateMessage, challengeMessage, rawAuthenticate []byte) bool {
	if len(exportedSessionKey) == 0 || !msg.NeedsMIC {
		return false
	}
	if msg.MICOffset <= 0 || msg.MICOffset+MICLength > len(rawAuthenticate) {
		return false
	}

	// Zero the MIC field in a copy, so the caller's buffer is untouched.
	zeroed := make([]byte, len(rawAuthenticate))
	copy(zeroed, rawAuthenticate)
	for i := msg.MICOffset; i < msg.MICOffset+MICLength; i++ {
		zeroed[i] = 0x00
	}

	mac := hmac.New(md5.New, exportedSessionKey)
	mac.Write(negotiateMessage)
	mac.Write(challengeMessage)
	mac.Write(zeroed)

	return hmac.Equal(msg.MIC[:], mac.Sum(nil))
}

// ntlmv2BlobAvPairsOffset is the offset of the AV_PAIRs inside an NTLMv2
// NtChallengeResponse: NTProofStr (16) followed by the NTLMv2_CLIENT_CHALLENGE
// fixed part — RespType, HiRespType, Reserved1 (2), Reserved2 (4), TimeStamp
// (8), ChallengeFromClient (8) and Reserved3 (4) ([MS-NLMP] 2.2.2.7).
const ntlmv2BlobAvPairsOffset = 16 + 28

// AnnouncesMIC reports whether the NTLMv2 response carries an MsvAvFlags AV_PAIR
// with the MIC-present bit set, meaning the client committed to sending a MIC
// ([MS-NLMP] 3.2.5.1.2).
//
// Unlike NeedsMIC, which Unmarshal infers from the message layout, this flag sits
// inside the blob that the NTProofStr authenticates, so a relay cannot clear it
// without invalidating the response. An acceptor uses it to detect a MIC that was
// stripped in flight.
//
// Returns:
//   - true when the NtChallengeResponse is NTLMv2 and its MsvAvFlags has the
//     MIC-present bit set
func (msg *AuthenticateMessage) AnnouncesMIC() bool {
	if len(msg.NtChallengeResponse) <= ntlmv2BlobAvPairsOffset {
		return false
	}

	pairs, err := targetinfo.ParseTargetInfo(msg.NtChallengeResponse[ntlmv2BlobAvPairsOffset:])
	if err != nil {
		return false
	}
	value, ok := pairs[avpair.MsvAvFlags]
	if !ok || len(value) != 4 {
		return false
	}

	return binary.LittleEndian.Uint32(value)&avpair.MsvAvFlagMICPresent != 0
}

// Marshal serializes the AuthenticateMessage into a byte slice
func (msg *AuthenticateMessage) Marshal() ([]byte, error) {
	// Offset, in bytes, from the start of the AUTHENTICATE_MESSAGE to the payload.
	// The 64-byte fixed header is followed by the Version slot when a version is
	// negotiated or the caller needs the zero-filled form, then the MIC when used.
	hasVersion := msg.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION)
	offset := 64
	if hasVersion || msg.IncludeZeroVersion {
		offset += 8
	}
	if msg.NeedsMIC {
		offset += 16
	}

	// Write payload data first to compute offsets. The payload is laid out in the
	// canonical Windows-client order — DomainName, UserName, Workstation,
	// LmChallengeResponse, NtChallengeResponse, EncryptedRandomSessionKey — which
	// Windows Server 2016 expects (it rejects an out-of-order payload with
	// STATUS_INVALID_PARAMETER even though the field offsets are self-describing).
	payload := []byte{}

	// Domain name
	msg.DomainNameFields.Len = uint16(len(msg.DomainName))
	msg.DomainNameFields.MaxLen = uint16(len(msg.DomainName))
	msg.DomainNameFields.BufferOffset = uint32(offset)
	offset += len(msg.DomainName)
	payload = append(payload, msg.DomainName...)

	// User name
	msg.UserNameFields.Len = uint16(len(msg.UserName))
	msg.UserNameFields.MaxLen = uint16(len(msg.UserName))
	msg.UserNameFields.BufferOffset = uint32(offset)
	offset += len(msg.UserName)
	payload = append(payload, msg.UserName...)

	// Workstation
	msg.WorkstationFields.Len = uint16(len(msg.Workstation))
	msg.WorkstationFields.MaxLen = uint16(len(msg.Workstation))
	msg.WorkstationFields.BufferOffset = uint32(offset)
	offset += len(msg.Workstation)
	payload = append(payload, msg.Workstation...)

	// LM response
	msg.LmChallengeResponseFields.Len = uint16(len(msg.LmChallengeResponse))
	msg.LmChallengeResponseFields.MaxLen = uint16(len(msg.LmChallengeResponse))
	msg.LmChallengeResponseFields.BufferOffset = uint32(offset)
	offset += len(msg.LmChallengeResponse)
	payload = append(payload, msg.LmChallengeResponse...)

	// NT response
	msg.NtChallengeResponseFields.Len = uint16(len(msg.NtChallengeResponse))
	msg.NtChallengeResponseFields.MaxLen = uint16(len(msg.NtChallengeResponse))
	msg.NtChallengeResponseFields.BufferOffset = uint32(offset)
	offset += len(msg.NtChallengeResponse)
	payload = append(payload, msg.NtChallengeResponse...)

	// Encrypted random session key
	msg.EncryptedRandomSessionKeyFields.Len = uint16(len(msg.EncryptedRandomSessionKey))
	msg.EncryptedRandomSessionKeyFields.MaxLen = uint16(len(msg.EncryptedRandomSessionKey))
	msg.EncryptedRandomSessionKeyFields.BufferOffset = uint32(offset)
	offset += len(msg.EncryptedRandomSessionKey)
	payload = append(payload, msg.EncryptedRandomSessionKey...)

	// Write data section
	marshalledData := []byte{}

	// Write header
	msg.Header.MessageType = types.MESSAGE_TYPE_AUTHENTICATE
	msg.Header.Signature = header.NTLM_SIGNATURE
	marshalledHeader, err := msg.Header.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, marshalledHeader...)

	// Write LM response fields
	lmChallengeResponseFieldsBytes, err := msg.LmChallengeResponseFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, lmChallengeResponseFieldsBytes...)

	// Write NT response fields
	ntChallengeResponseFieldsBytes, err := msg.NtChallengeResponseFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, ntChallengeResponseFieldsBytes...)

	// Write domain fields
	domainNameFieldsBytes, err := msg.DomainNameFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, domainNameFieldsBytes...)

	// Write username fields
	userNameFieldsBytes, err := msg.UserNameFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, userNameFieldsBytes...)

	// Write workstation fields
	workstationFieldsBytes, err := msg.WorkstationFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, workstationFieldsBytes...)

	// Write session key fields
	encryptedRandomSessionKeyFieldsBytes, err := msg.EncryptedRandomSessionKeyFields.Marshal()
	if err != nil {
		return nil, err
	}
	marshalledData = append(marshalledData, encryptedRandomSessionKeyFieldsBytes...)

	// Write negotiate flags
	buf := make([]byte, 4)
	binary.LittleEndian.PutUint32(buf, uint32(msg.NegotiateFlags))
	marshalledData = append(marshalledData, buf...)

	// The version bytes are zero when the flag is clear.
	if hasVersion {
		byteStream, err := msg.Version.Marshal()
		if err != nil {
			return nil, err
		}
		marshalledData = append(marshalledData, byteStream...)
	} else if msg.IncludeZeroVersion {
		marshalledData = append(marshalledData, make([]byte, 8)...)
	}

	// Write the 16-byte MIC field only when a MIC is in use. When NeedsMIC is set,
	// the field is zero while ComputeMIC marshals the message to hash it, then holds
	// the computed MIC.
	if msg.NeedsMIC {
		marshalledData = append(marshalledData, msg.MIC[:]...)
	}

	// Write payload
	marshalledData = append(marshalledData, payload...)

	return marshalledData, nil
}

// Unmarshal deserializes a byte slice into an AuthenticateMessage
// MICLength is the length in bytes of the AUTHENTICATE_MESSAGE message integrity
// code.
const MICLength = 16

// authenticateFixedLength is the length in bytes of the part of an
// AUTHENTICATE_MESSAGE that is always present: Signature (8), MessageType (4),
// six 8-byte field descriptors and NegotiateFlags (4).
const authenticateFixedLength = 64

// payloadStart returns the lowest buffer offset among the payload fields, which
// is where the fixed part of the message ends. A field with a zero length carries
// no payload and its offset is not meaningful, so it is skipped.
//
// It is only valid once the field descriptors have been read.
func (msg *AuthenticateMessage) payloadStart() uint64 {
	start := uint64(0)
	consider := func(length uint16, offset uint32) {
		if length == 0 {
			return
		}
		if start == 0 || uint64(offset) < start {
			start = uint64(offset)
		}
	}
	consider(msg.LmChallengeResponseFields.Len, msg.LmChallengeResponseFields.BufferOffset)
	consider(msg.NtChallengeResponseFields.Len, msg.NtChallengeResponseFields.BufferOffset)
	consider(msg.DomainNameFields.Len, msg.DomainNameFields.BufferOffset)
	consider(msg.UserNameFields.Len, msg.UserNameFields.BufferOffset)
	consider(msg.WorkstationFields.Len, msg.WorkstationFields.BufferOffset)
	consider(msg.EncryptedRandomSessionKeyFields.Len, msg.EncryptedRandomSessionKeyFields.BufferOffset)
	return start
}

func (msg *AuthenticateMessage) Unmarshal(data []byte) (int, error) {
	totalBytesRead := 0

	// The only fields every AUTHENTICATE_MESSAGE carries are the signature, the
	// message type, the six field descriptors and NegotiateFlags: 64 bytes. Version
	// and MIC are optional ([MS-NLMP] 2.2.1.3), so a message without a MIC is
	// shorter than 88 bytes -- an anonymous AUTHENTICATE with an empty domain and
	// workstation is 72 bytes plus a 1-byte LmChallengeResponse. Both optional
	// fields are bounds-checked where they are read below.
	if len(data) < authenticateFixedLength {
		return 0, fmt.Errorf("data too short to be a valid AuthenticateMessage")
	}

	// Read header
	bytesRead, err := msg.Header.Unmarshal(data)
	if err != nil {
		return 0, err
	}
	if err := msg.Header.Expect(types.MESSAGE_TYPE_AUTHENTICATE); err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read LM response fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read LmChallengeResponseFields in AuthenticateMessage")
	}
	bytesRead, err = msg.LmChallengeResponseFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read NT response fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read NtChallengeResponseFields in AuthenticateMessage")
	}
	bytesRead, err = msg.NtChallengeResponseFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read domain fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read DomainNameFields in AuthenticateMessage")
	}
	bytesRead, err = msg.DomainNameFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read username fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read UserNameFields in AuthenticateMessage")
	}
	bytesRead, err = msg.UserNameFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read workstation fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read WorkstationFields in AuthenticateMessage")
	}
	bytesRead, err = msg.WorkstationFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read session key fields
	if len(data) < 16 {
		return 0, fmt.Errorf("data too short to read EncryptedRandomSessionKeyFields in AuthenticateMessage")
	}
	bytesRead, err = msg.EncryptedRandomSessionKeyFields.Unmarshal(data[totalBytesRead:])
	if err != nil {
		return 0, err
	}
	totalBytesRead += bytesRead

	// Read negotiate flags
	if len(data) < 4 {
		return 0, fmt.Errorf("data too short to read NegotiateFlags in AuthenticateMessage")
	}
	msg.NegotiateFlags = flags.NegotiateFlags(binary.LittleEndian.Uint32(data[totalBytesRead : totalBytesRead+4]))
	totalBytesRead += 4

	// Read version if needed
	if (msg.NegotiateFlags & flags.NTLMSSP_NEGOTIATE_VERSION) != 0 {
		if (totalBytesRead + 8) > len(data) {
			return 0, fmt.Errorf("data too short to read Version in AuthenticateMessage")
		}
		if msg.Version == nil {
			msg.Version = &version.Version{}
		}
		bytesRead, err = msg.Version.Unmarshal(data[totalBytesRead : totalBytesRead+8])
		if err != nil {
			return 0, err
		}
		totalBytesRead += bytesRead
	} else {
		msg.Version = nil
		// Read 8 bytes of zeros
		totalBytesRead += 8
	}

	// Read the MIC when one is present.
	//
	// The MIC is not self-describing: nothing in the fixed header announces it. It
	// occupies the 16 bytes immediately before the payload, so it is located from
	// where the payload starts rather than from the cursor above. That matters,
	// because two layouts appear in the wild and they put the payload in different
	// places: [MS-NLMP] treats Version as always present (payload at 72 without a
	// MIC, 88 with one), while this implementation's Marshal omits Version when
	// NTLMSSP_NEGOTIATE_VERSION is clear (payload at 64, or 80 with a MIC).
	// Deriving the offset from the payload handles both, and a MIC is present in
	// either layout exactly when the payload starts at 80 or beyond.
	//
	// Without this the MIC a client sent was silently discarded, so an acceptor had
	// nothing to verify and a tampered MIC was indistinguishable from a correct
	// one.
	if payloadStart := msg.payloadStart(); payloadStart >= 80 {
		if payloadStart > uint64(len(data)) {
			return 0, fmt.Errorf("data too short to read MIC in AuthenticateMessage")
		}
		// payloadStart is at least 80, so the MIC begins at 64 or beyond and the
		// subtraction cannot reach back into the fixed part.
		micOffset := int(payloadStart) - MICLength
		copy(msg.MIC[:], data[micOffset:int(payloadStart)])
		msg.NeedsMIC = true
		msg.MICOffset = micOffset
	}

	// Read payload section.
	//
	// The bounds are computed in 64-bit. BufferOffset is a 32-bit field taken
	// straight off the wire, and int is 32 bits on a 32-bit host -- which this
	// builds and tests for -- so int(BufferOffset) turns a large offset into a
	// negative index, which passes an upper-bound check and then panics in the
	// slice expression. uint64 cannot overflow for a uint32 offset plus a uint16
	// length and cannot go negative, whatever the width of int.

	// LM response
	lmChallengeResponseStart := uint64(msg.LmChallengeResponseFields.BufferOffset)
	lmChallengeResponseEnd := lmChallengeResponseStart + uint64(msg.LmChallengeResponseFields.Len)
	if lmChallengeResponseEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read LmChallengeResponse in payload section in AuthenticateMessage")
	}
	msg.LmChallengeResponse = data[lmChallengeResponseStart:lmChallengeResponseEnd]
	totalBytesRead += int(msg.LmChallengeResponseFields.Len)

	// NT response
	ntChallengeResponseStart := uint64(msg.NtChallengeResponseFields.BufferOffset)
	ntChallengeResponseEnd := ntChallengeResponseStart + uint64(msg.NtChallengeResponseFields.Len)
	if ntChallengeResponseEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read NtChallengeResponse in payload section in AuthenticateMessage")
	}
	msg.NtChallengeResponse = data[ntChallengeResponseStart:ntChallengeResponseEnd]
	totalBytesRead += int(msg.NtChallengeResponseFields.Len)

	// Domain name
	domainNameStart := uint64(msg.DomainNameFields.BufferOffset)
	domainNameEnd := domainNameStart + uint64(msg.DomainNameFields.Len)
	if domainNameEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read DomainName in payload section in AuthenticateMessage")
	}
	msg.DomainName = data[domainNameStart:domainNameEnd]
	totalBytesRead += int(msg.DomainNameFields.Len)

	// User name
	userNameStart := uint64(msg.UserNameFields.BufferOffset)
	userNameEnd := userNameStart + uint64(msg.UserNameFields.Len)
	if userNameEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read UserName in payload section in AuthenticateMessage")
	}
	msg.UserName = data[userNameStart:userNameEnd]
	totalBytesRead += int(msg.UserNameFields.Len)

	// Workstation
	workstationStart := uint64(msg.WorkstationFields.BufferOffset)
	workstationEnd := workstationStart + uint64(msg.WorkstationFields.Len)
	if workstationEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read Workstation in payload section in AuthenticateMessage")
	}
	msg.Workstation = data[workstationStart:workstationEnd]
	totalBytesRead += int(msg.WorkstationFields.Len)

	// Encrypted random session key
	encryptedRandomSessionKeyStart := uint64(msg.EncryptedRandomSessionKeyFields.BufferOffset)
	encryptedRandomSessionKeyEnd := encryptedRandomSessionKeyStart + uint64(msg.EncryptedRandomSessionKeyFields.Len)
	if encryptedRandomSessionKeyEnd > uint64(len(data)) {
		return 0, fmt.Errorf("data too short to read EncryptedRandomSessionKey in payload section in AuthenticateMessage")
	}
	msg.EncryptedRandomSessionKey = data[encryptedRandomSessionKeyStart:encryptedRandomSessionKeyEnd]
	totalBytesRead += int(msg.EncryptedRandomSessionKeyFields.Len)

	return totalBytesRead, nil
}

// GetMessageType returns the message type of the AuthenticateMessage
func (msg *AuthenticateMessage) GetMessageType() uint32 {
	return uint32(msg.Header.MessageType)
}
