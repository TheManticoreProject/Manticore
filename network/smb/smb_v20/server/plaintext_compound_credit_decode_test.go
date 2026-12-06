package server

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

func TestPlaintextCompoundStopsDecodingAtInvalidCredit(t *testing.T) {
	msg := message.NewMessage()
	msg.SetCommand(commands.NewEchoRequest())
	wire, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	wire = append(wire, 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(wire[20:24], uint32(len(wire)))
	frame := bytes.Repeat(wire, 16384)
	binary.LittleEndian.PutUint32(frame[len(frame)-len(wire)+20:], 0)
	s, err := NewServer(Config{})
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(1, func() {
		c := newConnection(s, discardTransport{}, nil)
		c.dialect = dialects.SMB2_DIALECT_3_1_1
		if err := c.handleFrame(frame); err == nil {
			t.Fatal("duplicate sequence IDs accepted")
		}
	})
	if allocs > 128 {
		t.Fatalf("rejected plaintext compound allocated %.0f objects, want at most 128", allocs)
	}
}
