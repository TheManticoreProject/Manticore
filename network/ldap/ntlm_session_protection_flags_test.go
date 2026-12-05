package ldap

import (
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
)

func TestLDAPNTLMKeepsOnlyNegotiatedSessionProtection(t *testing.T) {
	const domain, user, password = "TMP", "user", "Passw0rd!"
	const alwaysSign = flags.NTLMSSP_NEGOTIATE_ALWAYS_SIGN
	const layer = flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_SEAL
	const mask = alwaysSign | layer
	info, err := targetinfo.BuildServerTargetInfo("DC01", domain, "dc01.tmp.local", "tmp.local", []byte{4, 3, 2, 1, 0, 0, 0, 0})
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name        string
		reply, want flags.NegotiateFlags
	}{
		{"always sign", alwaysSign, alwaysSign},
		{"no always sign", 0, 0},
		{"unsolicited security layer", mask, alwaysSign},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &nativeNTLMNegotiator{domain: domain}
			offer, err := client.Negotiate(domain, "")
			if err != nil {
				t.Fatal(err)
			}
			server := spnego.NewAcceptContext(domain, challenge.TargetTypeDomain, info)
			server.CredentialLookup = func(gotDomain, gotUser string) ([16]byte, bool) {
				return nt.NTHash(password), strings.EqualFold(gotDomain, domain) && strings.EqualFold(gotUser, user)
			}
			if _, err := server.AcceptNegotiateToken(offer); err != nil {
				t.Fatal(err)
			}
			if got := server.Negotiate.NegotiateFlags & mask; got != alwaysSign {
				t.Errorf("NEGOTIATE protection flags = %#x, want %#x", uint32(got), uint32(alwaysSign))
			}
			server.Challenge.NegotiateFlags = server.Challenge.NegotiateFlags&^mask | tt.reply
			challengeBytes, err := server.Challenge.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			server.ChallengeMessageBytes = challengeBytes
			token, err := client.ChallengeResponse(challengeBytes, user, nt.NTHashHex(password))
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AcceptAuthenticateToken(token); err != nil {
				t.Fatal(err)
			}
			if got := server.Authenticate.NegotiateFlags & mask; got != tt.want {
				t.Errorf("AUTHENTICATE protection flags = %#x, want %#x", uint32(got), uint32(tt.want))
			}
			if !server.Authenticate.AnnouncesMIC() || !server.Authenticate.NeedsMIC {
				t.Fatal("AUTHENTICATE omitted the required MIC")
			}
			if err := server.Verify(); err != nil {
				t.Fatalf("AUTHENTICATE and MIC verification: %v", err)
			}
		})
	}
}
