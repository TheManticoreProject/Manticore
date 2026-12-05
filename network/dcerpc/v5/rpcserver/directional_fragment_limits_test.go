package rpcserver

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

func TestBindNegotiatesDirectionalFragmentLimits(t *testing.T) {
	tests := []struct {
		name      string
		peerXmit  uint16
		peerRecv  uint16
		replyXmit uint16
		replyRecv uint16
	}{
		{"asymmetric", 1024, 2048, 2048, 1024},
		{"cap server transmit", 1024, 65535, 4280, 1024},
		{"cap server receive", 65535, 2048, 2048, 4280},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := &stubService{answer: bytes.Repeat([]byte{0x5a}, 9000)}
			association := New(service).OpenWithEndpoint(`\PIPE\srvsvc`)
			bind := bindRequest(t, 1, test.peerRecv, testSyntax())
			binary.LittleEndian.PutUint16(bind[pdu.HeaderSize:], test.peerXmit)

			reply, err := association.Handle(bind)
			if err != nil {
				t.Fatal(err)
			}
			var ack pdu.BindAck
			if _, err := ack.Unmarshal(reply); err != nil {
				t.Fatal(err)
			}
			if ack.MaxXmitFrag != test.replyXmit || ack.MaxRecvFrag != test.replyRecv {
				t.Errorf("bind_ack transmit/receive = %d/%d, want %d/%d",
					ack.MaxXmitFrag, ack.MaxRecvFrag, test.replyXmit, test.replyRecv)
			}
			assertReplyFragmentLimit(t, association, test.replyXmit, service.answer)
		})
	}
}

func TestAlterContextPreservesBindFragmentLimits(t *testing.T) {
	service := &stubService{answer: bytes.Repeat([]byte{0x5a}, 6000)}
	association := New(service).OpenWithEndpoint(`\PIPE\srvsvc`)
	bind := bindRequest(t, 1, 1024, testSyntax())
	binary.LittleEndian.PutUint16(bind[pdu.HeaderSize:], 2048)
	if _, err := association.Handle(bind); err != nil {
		t.Fatal(err)
	}
	alter := alterContextRequest(t, 2, pdu.ContextElement{
		ContextID:        1,
		AbstractSyntax:   testSyntax(),
		TransferSyntaxes: []syntax.SyntaxID{syntax.NDRTransferSyntax()},
	})
	reply, err := association.Handle(alter)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply) < pdu.HeaderSize+4 || pdu.PacketType(reply[2]) != pdu.PacketTypeAlterContextResp || association.Bound() != 2 {
		t.Fatalf("alter_context did not add the new context: %x", reply)
	}
	xmit := binary.LittleEndian.Uint16(reply[pdu.HeaderSize:])
	recv := binary.LittleEndian.Uint16(reply[pdu.HeaderSize+2:])
	if xmit != 1024 || recv != 2048 {
		t.Errorf("alter_context_resp transmit/receive = %d/%d, want established limits 1024/2048", xmit, recv)
	}
	assertReplyFragmentLimit(t, association, 1024, service.answer)
}

func assertReplyFragmentLimit(t *testing.T, association *Association, limit uint16, want []byte) {
	t.Helper()
	reply, err := association.Handle(callRequest(t, 3, 0, nil))
	if err != nil {
		t.Fatal(err)
	}
	var stub []byte
	for len(reply) > 0 {
		var header pdu.Header
		if _, err := header.Unmarshal(reply); err != nil {
			t.Fatal(err)
		}
		length := int(header.FragLength)
		if length < pdu.HeaderSize || length > len(reply) {
			t.Fatalf("invalid response fragment length %d in %d bytes", length, len(reply))
		}
		if header.FragLength > limit {
			t.Errorf("response fragment length = %d, want at most %d", length, limit)
		}
		var response pdu.Response
		if _, err := response.Unmarshal(reply[:length]); err != nil {
			t.Fatal(err)
		}
		stub = append(stub, response.Stub...)
		reply = reply[length:]
	}
	if !bytes.Equal(stub, want) {
		t.Fatalf("reassembled response contains %d bytes, want original %d bytes", len(stub), len(want))
	}
}
