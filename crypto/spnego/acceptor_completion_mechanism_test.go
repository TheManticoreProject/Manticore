package spnego

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
)

func TestAcceptorSelectsMechanismOnlyInFirstReply(t *testing.T) {
	accept := NewAcceptContext("LAB", challenge.TargetTypeDomain, serverTargetInfo(t, nil))
	accept.CredentialLookup = lookupFor(testDomain, testUsername, testPassword, nil)
	client := NewAuthContext(AuthTypeNTLM, testDomain, testUsername, testPassword, testWorkstation, true)
	v := version.DefaultVersion()
	negotiate, err := client.CreateNegotiateToken(clientNegotiateFlags, &v)
	if err != nil {
		t.Fatal(err)
	}
	challengeToken, err := accept.AcceptNegotiateToken(negotiate)
	if err != nil {
		t.Fatal(err)
	}
	first, err := parseFinalNegTokenResp(challengeToken)
	if err != nil {
		t.Fatalf("parse first reply: %v", err)
	}
	if !first.SupportedMech.Equal(NtlmOID) || first.NegState != NegStateAcceptIncomplete {
		t.Errorf("first reply mechanism = %v, state = %v, want NTLM and accept-incomplete", first.SupportedMech, first.NegState)
	}

	authenticate, err := client.CreateAuthenticateTokenFromChallengeToken(challengeToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := accept.AcceptAuthenticateToken(authenticate); err != nil {
		t.Fatal(err)
	}
	if err := accept.Verify(); err != nil {
		t.Fatal(err)
	}
	completionToken, err := accept.CompletionToken()
	if err != nil {
		t.Fatal(err)
	}
	final, err := parseFinalNegTokenResp(completionToken)
	if err != nil {
		t.Fatalf("parse final reply: %v", err)
	}
	if final.NegState != NegStateAcceptCompleted || len(final.ResponseToken) != 0 {
		t.Errorf("final reply state = %v, mechanism token length = %d, want accept-completed and no mechanism token", final.NegState, len(final.ResponseToken))
	}
	if len(final.SupportedMech) != 0 {
		t.Errorf("final reply repeated supportedMech %v", final.SupportedMech)
	}
}
