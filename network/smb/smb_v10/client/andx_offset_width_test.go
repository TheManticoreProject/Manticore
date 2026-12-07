package client_test

import (
	"bytes"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
)

func TestFileIOUsesNegotiatedAndXOffsetWidth(t *testing.T) {
	const maxBufferSize = 16644
	payload := bytes.Repeat([]byte{0x39, 0x7f}, (maxBufferSize-64)/2)

	for _, tc := range []struct {
		name       string
		dialect    string
		offset     uint64
		readWords  uint8
		writeWords uint8
		dataOffset int
	}{
		{"nt low offset", dialects.DIALECT_NT_LM_0_12, 0x1234, 12, 14, 64},
		{"nt high offset", dialects.DIALECT_NT_LM_0_12, 0x1_0000_1234, 12, 14, 64},
		{"legacy offset", dialects.DIALECT_LANMAN_2_1, 0x1234, 10, 12, 60},
	} {
		t.Run(tc.name+"/read", func(t *testing.T) {
			tr := &capturingTransport{response: marshalResponse(t, commands.NewReadAndxResponse())}
			c := newSessionClient(tr)
			c.Connection.SelectedDialect = tc.dialect
			if _, err := c.ReadFile(0x4242, tc.offset, 64); err != nil {
				t.Fatal(err)
			}
			msg := message.NewMessage()
			if err := msg.Unmarshal(tr.sent); err != nil {
				t.Fatal(err)
			}
			req := msg.Command.(*commands.ReadAndxRequest)
			if got := req.GetParameters().WordCount; got != tc.readWords {
				t.Errorf("READ_ANDX WordCount = %d, want %d", got, tc.readWords)
			}
			if got := uint64(req.OffsetHigh)<<32 | uint64(req.Offset); got != tc.offset {
				t.Errorf("READ_ANDX offset = %#x, want %#x", got, tc.offset)
			}
		})

		t.Run(tc.name+"/write", func(t *testing.T) {
			resp := commands.NewWriteAndxResponse()
			resp.Count = uint16(len(payload))
			tr := &capturingTransport{response: marshalResponse(t, resp)}
			c := newSessionClient(tr)
			c.Connection.SelectedDialect = tc.dialect
			c.Connection.Server.MaxBufferSize = maxBufferSize
			if n, err := c.WriteFile(0x4242, tc.offset, payload); err != nil || n != len(payload) {
				t.Fatalf("WriteFile = %d, %v, want %d bytes", n, err, len(payload))
			}
			msg := message.NewMessage()
			if err := msg.Unmarshal(tr.sent); err != nil {
				t.Fatal(err)
			}
			req := msg.Command.(*commands.WriteAndxRequest)
			if got := req.GetParameters().WordCount; got != tc.writeWords {
				t.Errorf("WRITE_ANDX WordCount = %d, want %d", got, tc.writeWords)
			}
			if got := uint64(req.OffsetHigh)<<32 | uint64(req.Offset); got != tc.offset {
				t.Errorf("WRITE_ANDX offset = %#x, want %#x", got, tc.offset)
			}
			if got := int(req.DataOffset); got != tc.dataOffset {
				t.Errorf("WRITE_ANDX DataOffset = %d, want %d", got, tc.dataOffset)
			}
			if !bytes.Equal(req.Data, payload) || len(tr.sent) > maxBufferSize {
				t.Errorf("WRITE_ANDX emitted %d bytes with incorrect data or exceeded MaxBufferSize", len(tr.sent))
			}
		})
	}
}
