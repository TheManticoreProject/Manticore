package rpcserver

import (
	"math"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport"
)

func TestBindAckSecondaryAddressPerAssociation(t *testing.T) {
	dispatcher := New(&stubService{})
	longPipe := `\PIPE\` + strings.Repeat("x", 1500)
	for _, test := range []struct {
		name     string
		endpoint string
		want     string
		maxRecv  uint16
	}{
		{name: "TCP listener port", endpoint: "49667", want: "49667"},
		{name: "unknown endpoint"},
		{name: "embedded NUL", endpoint: "135\x00ignored"},
		{name: "unencodable length", endpoint: strings.Repeat("x", math.MaxUint16)},
		{name: "address overflows fragment", endpoint: strings.Repeat("x", math.MaxUint16-1)},
		{name: "address exceeds peer fragment limit", endpoint: longPipe, maxRecv: transport.MinFragSize},
		{name: "address fits larger fragment", endpoint: longPipe, want: longPipe, maxRecv: 2048},
	} {
		t.Run(test.name, func(t *testing.T) {
			maxRecv := test.maxRecv
			if maxRecv == 0 {
				maxRecv = DefaultMaxFragment
			}
			var association *Association
			if test.endpoint == "" {
				association = dispatcher.Open()
			} else {
				association = dispatcher.OpenWithEndpoint(test.endpoint)
			}
			if len(test.endpoint) >= math.MaxUint16 && association.endpoint != "" {
				t.Error("association kept an endpoint whose encoded length cannot fit in port_any_t")
			}
			reply, err := association.Handle(bindRequest(t, 7, maxRecv, testSyntax()))
			if err != nil {
				t.Fatal(err)
			}
			var ack pdu.BindAck
			if _, err := ack.Unmarshal(reply); err != nil {
				t.Fatal(err)
			}
			if int(ack.Header.FragLength) != len(reply) {
				t.Errorf("bind_ack fragment length = %d, want %d", ack.Header.FragLength, len(reply))
			}
			if len(reply) > int(maxRecv) {
				t.Errorf("bind_ack fragment length %d exceeds peer receive limit %d", len(reply), maxRecv)
			}
			if ack.SecondaryAddress != test.want {
				t.Errorf("bind_ack secondary address length = %d, want %q", len(ack.SecondaryAddress), test.want)
			}
		})
	}
}
