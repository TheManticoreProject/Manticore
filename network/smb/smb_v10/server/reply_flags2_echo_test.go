package server

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
)

func TestEchoReplyPreservesClientFlags2(t *testing.T) {
	_, addr := testServer(t)
	client := dialServer(t, addr)

	for _, tc := range []struct {
		name string
		sent flags2.Flags2
		want uint16
	}{
		{"ordinary request", 0xc801, 0xc801},
		{"extended attributes", 0xc803, 0xc803},
		{"signature required hint", 0xc811, 0xc811},
		{"long path name", 0xc841, 0xc841},
		{"all three", 0xc853, 0xc853},
		{"unsigned uncompressed response", 0xc80d, 0xc801},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := newRequest(codes.SMB_COM_ECHO)
			request.Header.Flags2 = tc.sent
			echo := commands.NewEchoRequest()
			echo.EchoCount = 1
			echo.Data = []byte{0x50}
			request.AddCommand(echo)

			sendRequest(t, client, request)
			response, wire := receiveResponse(t, client)
			if response.Header.Status != 0 {
				t.Fatalf("ECHO replied with status %#08x", response.Header.Status)
			}
			if got := binary.LittleEndian.Uint16(wire[10:12]); got != tc.want {
				t.Errorf("wire Flags2 = %#04x, want %#04x", got, tc.want)
			}
		})
	}
}
