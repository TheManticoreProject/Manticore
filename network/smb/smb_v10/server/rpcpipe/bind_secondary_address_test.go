package rpcpipe

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/rpcserver"
)

func TestPipeBindAckReportsOpenedEndpoint(t *testing.T) {
	handler := New(Options{Services: map[string][]rpcserver.Service{
		"/PIPE/Custom/Service/": {&srvsvcService{}},
		"niño":                  {&srvsvcService{}},
	}})
	for _, test := range []struct {
		name     string
		pipe     string
		abstract syntax.SyntaxID
		want     string
		accepted bool
	}{
		{name: "srvsvc", pipe: `\PiPe\SrvSvc`, abstract: srvsvcSyntax(), want: `\PIPE\srvsvc`, accepted: true},
		{name: "wkssvc", pipe: "wkssvc", abstract: wkssvcSyntax(), want: `\PIPE\wkssvc`, accepted: true},
		{name: "rejected interface", pipe: "wkssvc", abstract: srvsvcSyntax(), want: `\PIPE\wkssvc`},
		{name: "registered custom pipe", pipe: `\pipe\CUSTOM\SERVICE`, abstract: srvsvcSyntax(), want: `\PIPE\custom\service`, accepted: true},
		{name: "Unicode pipe stays usable", pipe: "niño", abstract: srvsvcSyntax(), accepted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			rpc := openInvoker(t, handler, test.pipe)
			bind := pdu.Bind{
				Header:      pdu.NewHeader(pdu.PacketTypeBind, pdu.PFCFirstFrag|pdu.PFCLastFrag, 1),
				MaxXmitFrag: 4280,
				MaxRecvFrag: 4280,
				ContextList: []pdu.ContextElement{{
					AbstractSyntax:   test.abstract,
					TransferSyntaxes: []syntax.SyntaxID{syntax.NDRTransferSyntax()},
				}},
			}
			rawBind, err := bind.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			rawAck, more, err := rpc.session.Transact(rawBind, maxPipeAnswer)
			if err != nil || more {
				t.Fatalf("pipe bind: more=%t, err=%v", more, err)
			}
			var ack pdu.BindAck
			if _, err := ack.Unmarshal(rawAck); err != nil {
				t.Fatal(err)
			}
			if ack.Accepted() != test.accepted {
				t.Errorf("bind accepted = %t, want %t", ack.Accepted(), test.accepted)
			}
			if ack.SecondaryAddress != test.want {
				t.Errorf("bind secondary address = %q, want %q", ack.SecondaryAddress, test.want)
			}
			addressLen := int(binary.LittleEndian.Uint16(rawAck[24:26]))
			wantLen := len(test.want)
			if wantLen != 0 {
				wantLen++
			}
			if addressLen != wantLen {
				t.Errorf("secondary address wire length = %d, want %d", addressLen, wantLen)
			} else if addressLen != 0 && rawAck[26+addressLen-1] != 0 {
				t.Error("secondary address was not NUL terminated")
			}

			if test.accepted {
				rawBind[2] = byte(pdu.PacketTypeAlterContext)
				alter, more, err := rpc.session.Transact(rawBind, maxPipeAnswer)
				if err != nil || more {
					t.Fatalf("pipe alter_context: more=%t, err=%v", more, err)
				}
				hdr, err := pdu.PeekHeader(alter)
				if err != nil || hdr.PacketType != pdu.PacketTypeAlterContextResp {
					t.Fatalf("alter_context response header = %v, err=%v", hdr, err)
				}
				if got := binary.LittleEndian.Uint16(alter[24:26]); got != 0 {
					t.Errorf("alter_context response secondary address length = %d, want 0", got)
				}
			}
		})
	}
}
