package client

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

func TestNegotiateCapabilityMaskMatchesOfferedDialects(t *testing.T) {
	for _, test := range []struct {
		name      string
		offered   []dialects.Dialect
		selected  dialects.Dialect
		explicit  capabilities.Capabilities
		forbidden capabilities.Capabilities
		required  capabilities.Capabilities
	}{
		{
			name:      "SMB2 only clears the profile mask",
			offered:   []dialects.Dialect{dialects.SMB2_DIALECT_2_0_2, dialects.SMB2_DIALECT_2_1_0},
			selected:  dialects.SMB2_DIALECT_2_1_0,
			explicit:  capabilities.SMB2_GLOBAL_CAP_ENCRYPTION | capabilities.SMB2_GLOBAL_CAP_LARGE_MTU,
			forbidden: ^capabilities.Capabilities(0),
		},
		{
			name:      "default SMB3 omits unsupported multichannel",
			selected:  dialects.SMB2_DIALECT_3_1_1,
			forbidden: capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL,
			required:  capabilities.SMB2_GLOBAL_CAP_ENCRYPTION | capabilities.SMB2_GLOBAL_CAP_LARGE_MTU,
		},
		{
			name:     "SMB 3.0.2 retains configured capabilities",
			offered:  []dialects.Dialect{dialects.SMB2_DIALECT_2_1_0, dialects.SMB2_DIALECT_3_0_2},
			selected: dialects.SMB2_DIALECT_3_0_2,
			explicit: capabilities.SMB2_GLOBAL_CAP_ENCRYPTION,
			required: capabilities.SMB2_GLOBAL_CAP_ENCRYPTION,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := &fakeTransport{responses: [][]byte{cannedNegotiateResponseWithDialect(t, test.selected)}}
			client := newTestClient(transport)
			if test.offered != nil {
				client.Profile.Dialects = test.offered
				client.Profile.Capabilities = test.explicit
			}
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
			if unexpected := request.Capabilities & test.forbidden; unexpected != 0 {
				t.Errorf("NEGOTIATE carried unsupported capabilities %#08x", uint32(unexpected))
			}
			if missing := test.required &^ request.Capabilities; missing != 0 {
				t.Errorf("NEGOTIATE missing supported capabilities %#08x", uint32(missing))
			}
			if retained := client.Connection.ClientCapabilities; retained != request.Capabilities {
				t.Errorf("retained capabilities %#08x differ from wire %#08x", uint32(retained), uint32(request.Capabilities))
			}
		})
	}
}
