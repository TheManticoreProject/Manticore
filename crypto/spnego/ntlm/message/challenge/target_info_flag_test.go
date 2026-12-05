package challenge_test

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
)

func TestChallengeTargetInfoFlagMatchesPayload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		targetInfo []byte
	}{
		{name: "omitted"},
		{name: "present", targetInfo: []byte{0, 0, 0, 0}}, // MsvAvEOL
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := &negotiate.NegotiateMessage{
				NegotiateFlags: flags.NTLMSSP_NEGOTIATE_UNICODE | flags.NTLMSSP_NEGOTIATE_TARGET_INFO,
			}
			response, err := challenge.CreateChallengeMessage(request, [8]byte{1}, "", challenge.TargetTypeNone, tc.targetInfo, nil)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := response.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if len(wire) < 48 {
				t.Fatalf("CHALLENGE length = %d, want at least 48 bytes", len(wire))
			}
			wireFlags := flags.NegotiateFlags(binary.LittleEndian.Uint32(wire[20:24]))
			infoLen := int(binary.LittleEndian.Uint16(wire[40:42]))
			if infoLen != len(tc.targetInfo) {
				t.Fatalf("TargetInfoLen = %d, want %d", infoLen, len(tc.targetInfo))
			}
			if got := wireFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_TARGET_INFO); got != (infoLen > 0) {
				t.Fatalf("wire TARGET_INFO flag = %t with TargetInfoLen = %d", got, infoLen)
			}
		})
	}
}
