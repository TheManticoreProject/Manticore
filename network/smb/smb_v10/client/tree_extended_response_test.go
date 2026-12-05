package client_test

import (
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
)

func TestTreeConnectRequestsExtendedResponse(t *testing.T) {
	for _, test := range []struct {
		name     string
		extended bool
	}{
		{name: "standard reply"},
		{name: "extended reply", extended: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := commands.NewTreeConnectAndxResponse()
			reply.Extended = test.extended
			if test.extended {
				reply.MaximalShareAccessRights = 0x001f01ff
				reply.GuestMaximalShareAccessRights = 0x00120089
			}

			transport := &capturingTransport{response: marshalResponse(t, reply)}
			c := newSessionClient(transport)
			c.Connection.Server.Host = net.IPv4(192, 0, 2, 10)
			if err := c.TreeConnect("files"); err != nil {
				t.Fatalf("TreeConnect: %v", err)
			}

			msg := message.NewMessage()
			if err := msg.Unmarshal(transport.sent); err != nil {
				t.Fatalf("unmarshal sent request: %v", err)
			}
			request, ok := msg.Command.(*commands.TreeConnectAndxRequest)
			if !ok {
				t.Fatalf("sent command = %T, want *TreeConnectAndxRequest", msg.Command)
			}
			if request.Flags&0x0008 == 0 {
				t.Errorf("sent tree connect flags = %#04x, want bit 0x0008", request.Flags)
			}

			stored, ok := c.Connection.TreeConnectTable[c.Session.TreeID].(*commands.TreeConnectAndxResponse)
			if !ok {
				t.Fatal("TreeConnect did not store the response under the active tree ID")
			}
			if stored.Extended != test.extended ||
				stored.MaximalShareAccessRights != reply.MaximalShareAccessRights ||
				stored.GuestMaximalShareAccessRights != reply.GuestMaximalShareAccessRights {
				t.Errorf("stored extended = %t and masks = %#08x/%#08x, want %t and %#08x/%#08x",
					stored.Extended, stored.MaximalShareAccessRights, stored.GuestMaximalShareAccessRights,
					test.extended, reply.MaximalShareAccessRights, reply.GuestMaximalShareAccessRights)
			}
		})
	}
}
