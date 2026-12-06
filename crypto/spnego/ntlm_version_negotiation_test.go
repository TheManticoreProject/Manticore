package spnego

import (
	"bytes"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
)

func TestNTLMAuthenticateVersionFollowsBothOffers(t *testing.T) {
	clientVersion := version.NewVersion(7, 8, 12345, version.NTLMSSP_REVISION_W2K3)
	serverVersion := version.NewVersion(8, 9, 23456, version.NTLMSSP_REVISION_W2K3)
	cases := []struct {
		name      string
		client    *version.Version
		server    *version.Version
		anonymous bool
	}{
		{name: "both offer", client: &clientVersion, server: &serverVersion},
		{name: "client offer only", client: &clientVersion},
		{name: "server offer only", server: &serverVersion},
		{name: "neither offers"},
		{name: "anonymous offers neither", anonymous: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user, password := testUsername, testPassword
			if tc.anonymous {
				user, password = "", ""
			}
			client := NewAuthContext(AuthTypeNTLM, testDomain, user, password, testWorkstation, true)
			server := NewAcceptContext("LAB", challenge.TargetTypeDomain, serverTargetInfo(t, []byte{4, 3, 2, 1, 0, 0, 0, 0}))
			server.Version = tc.server
			server.CredentialLookup = lookupFor(testDomain, testUsername, testPassword, nil)
			offer, err := client.CreateNegotiateToken(clientNegotiateFlags&^flags.NTLMSSP_NEGOTIATE_VERSION, tc.client)
			if err != nil {
				t.Fatal(err)
			}
			reply, err := server.AcceptNegotiateToken(offer)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.CreateAuthenticateTokenFromChallengeToken(reply)
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AcceptAuthenticateToken(response); err != nil {
				t.Fatal(err)
			}

			auth := server.Authenticate
			negotiated := tc.client != nil && tc.server != nil
			if got := auth.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION); got != negotiated {
				t.Errorf("AUTHENTICATE VERSION flag = %v, want %v", got, negotiated)
			}
			if negotiated {
				if auth.Version == nil || *auth.Version != clientVersion {
					t.Errorf("AUTHENTICATE Version = %v, want client Version %v", auth.Version, clientVersion)
				}
			} else if auth.Version != nil || !bytes.Equal(server.AuthenticateMessageBytes[64:72], make([]byte, 8)) {
				t.Errorf("unnegotiated AUTHENTICATE does not have a zero Version slot")
			}
			if !tc.anonymous {
				if err := server.Verify(); err != nil {
					t.Fatalf("AUTHENTICATE and MIC verification: %v", err)
				}
			}
		})
	}
}
