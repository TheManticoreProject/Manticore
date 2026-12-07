package nbns

import (
	"net"
	"slices"
	"testing"
	"time"
)

func TestNodeStatusWildcardEchoesScope(t *testing.T) {
	nameServer := NewNetBIOSNameServer(false)
	if err := nameServer.RegisterName("HOST", "LAB.ONE", Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := nameServer.RegisterName("DEFAULT", "", Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
		t.Fatal(err)
	}
	server, err := NewUDPServer("127.0.0.1:0", nameServer)
	if err != nil {
		t.Fatal(err)
	}
	server.EnableNodeStatus(nil)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)

	conn, err := net.DialUDP("udp", nil, server.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, tc := range []struct {
		label, labels, scope, registered string
	}{
		{"unscoped", "", "", "DEFAULT"},
		{"scoped", "\x03Lab\x03One", "Lab.One", "HOST"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			const transactionID = 0x2234
			const scopeOffset = 12 + 1 + EncodedNameLength
			unscoped := buildNodeStatusRequest(transactionID)
			// Put the labels on the wire independently of the reply encoder.
			request := append(slices.Clone(unscoped[:scopeOffset]), tc.labels...)
			request = append(request, unscoped[scopeOffset:]...)
			if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(request); err != nil {
				t.Fatal(err)
			}
			var reply [MaxUDPSize]byte
			n, err := conn.Read(reply[:])
			if err != nil {
				t.Fatal(err)
			}
			var response NBNSPacket
			if _, err := response.Unmarshal(reply[:n]); err != nil {
				t.Fatal(err)
			}
			if response.Header.TransactionID != transactionID || response.Header.Flags != FlagResponse|FlagAuthoritative || len(response.Answers) != 1 {
				t.Fatalf("unexpected NBSTAT reply header: %+v", response.Header)
			}
			answer := response.Answers[0]
			if answer.Name.ScopeID != tc.scope {
				t.Errorf("answer scope = %q, want %q", answer.Name.ScopeID, tc.scope)
			}
			wantName := request[12 : scopeOffset+len(tc.labels)+1]
			if !slices.Equal(reply[12:12+len(wantName)], wantName) {
				t.Errorf("answer name bytes do not echo the question name %x", wantName)
			}
			result, err := parseNodeStatusRData(answer.RData)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Names) != 1 || result.Names[0].Name != tc.registered {
				t.Errorf("answer names = %+v, want only %q", result.Names, tc.registered)
			}
		})
	}
}

func TestMarshalWildcardRejectsInvalidScope(t *testing.T) {
	name := &NetBIOSName{Name: "*", ScopeID: "LAB..ONE"}
	if encoded, err := marshalName(name); err == nil {
		t.Fatalf("wildcard with empty interior scope label encoded as %x", encoded)
	}
}
