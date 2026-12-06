package client

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/authenticate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestSMB2DefaultOmitsUnconfiguredNTLMVersion(t *testing.T) {
	peer := &fakeTransport{responses: anonymousSessionSetupResponses(t, commands.SMB2_SESSION_FLAG_IS_NULL)}
	c := newTestClient(peer)
	c.Connection.Dialect = dialects.SMB2_DIALECT_3_1_1
	c.Workstation = "fixture-client"
	if err := c.SessionSetup(&credentials.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if len(peer.sent) != 2 {
		t.Fatalf("got %d SMB2 session setup legs", len(peer.sent))
	}
	decodeToken := func(raw []byte) []byte {
		t.Helper()
		m := message.NewMessage()
		if _, err := m.Unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		token, err := spnego.ExtractNTLMToken(m.Command.(*commands.SessionSetupRequest).SecurityBuffer)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	var offer negotiate.NegotiateMessage
	if _, err := offer.Unmarshal(decodeToken(peer.sent[0])); err != nil {
		t.Fatal(err)
	}
	if offer.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || offer.Version != nil {
		t.Error("SMB2 NEGOTIATE offered a hardcoded NTLM Version")
	}
	if len(offer.DomainName)+len(offer.Workstation) != 0 {
		t.Error("SMB2 NEGOTIATE sent client identity fields that were previously omitted")
	}
	var auth authenticate.AuthenticateMessage
	if _, err := auth.Unmarshal(decodeToken(peer.sent[1])); err != nil {
		t.Fatal(err)
	}
	if auth.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || auth.Version != nil {
		t.Error("SMB2 AUTHENTICATE advertised a hardcoded NTLM Version")
	}
}
