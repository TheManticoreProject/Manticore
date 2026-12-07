package commands

import (
	"bytes"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/command_interface"
)

func TestDecodedAndXRequestPreservesOffsetWidth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wide   command_interface.CommandInterface
		narrow command_interface.CommandInterface
	}{
		{"read", &ReadAndxRequest{OffsetHigh: 1}, NewReadAndxRequest()},
		{"write", &WriteAndxRequest{OffsetHigh: 1, Data: []byte{0x39, 0x7f}}, NewWriteAndxRequest()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wide, err := tc.wide.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			narrow, err := tc.narrow.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			zeroHigh := bytes.Clone(wide)
			endWords := 1 + 2*int(zeroHigh[0])
			clear(zeroHigh[endWords-4 : endWords])

			for _, raw := range [][]byte{zeroHigh, wide, narrow} {
				if _, err := tc.wide.Unmarshal(raw); err != nil {
					t.Fatal(err)
				}
				// Marshal rebuilds these buffers from the decoded fields.
				tc.wide.SetParameters(nil)
				tc.wide.SetData(nil)
				got, err := tc.wide.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, raw) {
					t.Errorf("AndX parameters changed during round trip: got %x, want %x", got, raw)
				}
			}
		})
	}
}
