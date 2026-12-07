package commands

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
)

func TestNegotiateNetnameLengthExcludesTerminatorAndPadding(t *testing.T) {
	for _, test := range []struct {
		name    string
		encoded []byte
	}{
		{name: "DC01", encoded: []byte{'D', 0, 'C', 0, '0', 0, '1', 0}},
		{name: "A😀", encoded: []byte{'A', 0, 0x3d, 0xd8, 0x00, 0xde}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := NewNegotiateRequest()
			request.AddDialect(dialects.SMB2_DIALECT_3_1_1)
			request.Contexts = []*NegotiateContext{
				NewNetnameContext(test.name),
				NewSigningCapabilitiesContext([]uint16{SMB2_SIGNING_ALG_AES_CMAC}),
			}
			wire, err := request.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			start := int(binary.LittleEndian.Uint32(wire[28:32])) - header.SMB2_HEADER_SIZE
			context := wire[start:]
			dataLength := int(binary.LittleEndian.Uint16(context[2:4]))
			if dataLength != len(test.encoded) {
				t.Fatalf("NETNAME DataLength = %d, want %d", dataLength, len(test.encoded))
			}
			if got := context[8 : 8+dataLength]; !bytes.Equal(got, test.encoded) {
				t.Fatalf("NETNAME data = % x, want % x", got, test.encoded)
			}

			dataEnd := 8 + dataLength
			next := (dataEnd + 7) &^ 7
			if padding := context[dataEnd:next]; !bytes.Equal(padding, make([]byte, len(padding))) {
				t.Fatalf("nonzero context alignment padding % x", padding)
			}
			if got := binary.LittleEndian.Uint16(context[next:]); got != SMB2_SIGNING_CAPABILITIES {
				t.Fatalf("following context type = %#04x, want signing capabilities", got)
			}
		})
	}
}
