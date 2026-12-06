package client

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

func TestNegotiateDoesNotOfferTransportEncryptionOnTCP(t *testing.T) {
	transport := &fakeTransport{responses: [][]byte{cannedNegotiateResponseWithDialect(t, dialects.SMB2_DIALECT_3_1_1)}}
	client := newTestClient(transport)
	if err := client.Negotiate(); err != nil {
		t.Fatal(err)
	}

	sent := message.NewMessage()
	if _, err := sent.Unmarshal(transport.sent[0]); err != nil {
		t.Fatal(err)
	}
	request, ok := sent.Command.(*commands.NegotiateRequest)
	if !ok {
		t.Fatalf("sent command is %T, want *NegotiateRequest", sent.Command)
	}
	seen := make(map[uint16]bool)
	for _, context := range request.Contexts {
		if context.ContextType == commands.SMB2_TRANSPORT_CAPABILITIES {
			t.Errorf("Direct TCP NEGOTIATE offered transport encryption, data % x", context.Data)
		}
		seen[context.ContextType] = true
	}

	for _, required := range []uint16{
		commands.SMB2_PREAUTH_INTEGRITY_CAPABILITIES,
		commands.SMB2_ENCRYPTION_CAPABILITIES,
		commands.SMB2_NETNAME_NEGOTIATE_CONTEXT_ID,
		commands.SMB2_SIGNING_CAPABILITIES,
	} {
		if !seen[required] {
			t.Errorf("missing NEGOTIATE context %#04x", required)
		}
	}
}
