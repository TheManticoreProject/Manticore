package spnego

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
)

func TestNTLMAuthenticateUsesNegotiatedSessionProtection(t *testing.T) {
	const sign = flags.NTLMSSP_NEGOTIATE_SIGN
	const seal = flags.NTLMSSP_NEGOTIATE_SEAL
	const alwaysSign = flags.NTLMSSP_NEGOTIATE_ALWAYS_SIGN
	const mask = sign | seal | alwaysSign
	tests := []struct {
		name                 string
		client, server, want flags.NegotiateFlags
	}{
		{"signed SMB", sign | alwaysSign, sign | alwaysSign, sign | alwaysSign},
		{"server only seal", sign | alwaysSign, mask, sign | alwaysSign},
		{"client only seal", mask, sign | alwaysSign, sign | alwaysSign},
		{"no matching protection", seal, sign | alwaysSign, 0},
		{"sign and seal", mask, mask, mask},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := version.DefaultVersion()
			info := serverTargetInfo(t, []byte{4, 3, 2, 1, 0, 0, 0, 0})
			server := NewAcceptContext("LAB", challenge.TargetTypeDomain, info)
			server.CredentialLookup = lookupFor(testDomain, testUsername, testPassword, nil)
			server.ChallengeProvider = func(raw []byte) ([]byte, error) {
				var offer negotiate.NegotiateMessage
				if _, err := offer.Unmarshal(raw); err != nil {
					return nil, err
				}
				response, err := challenge.CreateChallengeMessage(&offer, [8]byte{1, 2, 3, 4}, "LAB", challenge.TargetTypeDomain, info, &v)
				if err != nil {
					return nil, err
				}
				response.NegotiateFlags = response.NegotiateFlags&^mask | tt.server
				return response.Marshal()
			}
			client := NewAuthContext(AuthTypeNTLM, testDomain, testUsername, testPassword, testWorkstation, true)
			init, err := client.CreateNegotiateToken(clientNegotiateFlags&^mask|tt.client, &v)
			if err != nil {
				t.Fatal(err)
			}
			reply, err := server.AcceptNegotiateToken(init)
			if err != nil {
				t.Fatal(err)
			}
			auth, err := client.CreateAuthenticateTokenFromChallengeToken(reply)
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AcceptAuthenticateToken(auth); err != nil {
				t.Fatal(err)
			}
			if got := server.Authenticate.NegotiateFlags & mask; got != tt.want {
				t.Errorf("wire AUTHENTICATE protection flags = %#x, want %#x", uint32(got), uint32(tt.want))
			}
			if got := client.authenticateFlags & mask; got != tt.want {
				t.Errorf("retained protection flags = %#x, want %#x", uint32(got), uint32(tt.want))
			}
			if !server.Authenticate.AnnouncesMIC() {
				t.Fatal("AUTHENTICATE omitted the required MIC")
			}
			if err := server.Verify(); err != nil {
				t.Fatalf("AUTHENTICATE and MIC verification: %v", err)
			}
		})
	}
}
