package nbns

import (
	"errors"
	"net"
	"slices"
	"testing"
	"time"
)

func TestNodeStatusSelectsActiveNamesInScope(t *testing.T) {
	nameServer := NewNetBIOSNameServer(false)
	for _, record := range []struct {
		name, scope string
		nameType    NameType
	}{
		{"HOST", "LAB.ONE", Unique},
		{"OPS", "LAB.ONE", Group},
		{"OTHER", "LAB.TWO", Unique},
		{"DEFAULT", "", Unique},
		{"CONFLICT", "LAB.ONE", Unique},
		{"DEF-CONFLICT", "", Unique},
		{"K-HOST", "LAB.KILO", Unique},
		// The registration API accepts byte strings. Compare ASCII case only.
		{"LEGACY", "LAB.\u212aILO", Unique},
	} {
		if err := nameServer.RegisterName(record.name, record.scope, record.nameType, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := nameServer.MarkNameConflict("CONFLICT", "LAB.ONE"); err != nil {
		t.Fatal(err)
	}
	if err := nameServer.MarkNameConflict("DEF-CONFLICT", ""); err != nil {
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

	hosts := []NodeName{
		{Name: "HOST", Suffix: 0x20, Flags: NameFlagActive},
		{Name: "OPS", Suffix: 0x20, Flags: NameFlagActive | NameFlagGroup},
	}
	for _, tc := range []struct {
		label, name, scope string
		want               []NodeName
	}{
		{"named", "HOST", "LAB.ONE", hosts},
		{"mixed case", "HOST", "lab.One", hosts},
		{"second scope", "OTHER", "LAB.TWO", []NodeName{{Name: "OTHER", Suffix: 0x20, Flags: NameFlagActive}}},
		{"unscoped wildcard", "*", "", []NodeName{{Name: "DEFAULT", Suffix: 0x20, Flags: NameFlagActive}}},
		{"ASCII comparison", "K-HOST", "lab.kilo", []NodeName{{Name: "K-HOST", Suffix: 0x20, Flags: NameFlagActive}}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			const transactionID = 0x2231
			request := NBNSPacket{
				Header: NBNSHeader{TransactionID: transactionID, Questions: 1},
				Questions: []NBNSQuestion{{
					Name:  &NetBIOSName{Name: tc.name, ScopeID: tc.scope},
					Type:  QuestionTypeNBSTAT,
					Class: QuestionClassIn,
				}},
			}
			data, err := request.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.DialUDP("udp", nil, server.conn.LocalAddr().(*net.UDPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(data); err != nil {
				t.Fatal(err)
			}
			var reply [MaxUDPSize]byte
			n, err := conn.Read(reply[:])
			if err != nil {
				t.Fatal(err)
			}
			result, matched, err := parseNodeStatusResponse(reply[:n], transactionID)
			if err != nil || !matched {
				t.Fatalf("parseNodeStatusResponse: matched=%v, error=%v", matched, err)
			}
			if !slices.Equal(result.Names, tc.want) {
				t.Fatalf("scope %q returned %+v, want %+v", tc.scope, result.Names, tc.want)
			}
		})
	}
}

func TestNodeStatusRejectsScopeWithEmbeddedDot(t *testing.T) {
	nameServer := NewNetBIOSNameServer(false)
	if err := nameServer.RegisterName("HOST", "LAB.ONE", Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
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

	const transactionID = 0x2233
	request := NBNSPacket{
		Header: NBNSHeader{TransactionID: transactionID, Questions: 1},
		Questions: []NBNSQuestion{{
			Name:  &NetBIOSName{Name: "HOST", ScopeID: "LAB.ONE"},
			Type:  QuestionTypeNBSTAT,
			Class: QuestionClassIn,
		}},
	}
	valid, err := request.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(valid); err != nil {
		t.Fatal(err)
	}
	var reply [MaxUDPSize]byte
	n, err := conn.Read(reply[:])
	if err != nil {
		t.Fatalf("valid two-label scope: %v", err)
	}
	result, matched, err := parseNodeStatusResponse(reply[:n], transactionID)
	if err != nil || !matched || len(result.Names) != 1 || result.Names[0].Name != "HOST" {
		t.Fatalf("valid two-label scope returned %+v, matched=%v, error=%v", result, matched, err)
	}

	// Replace the two scope labels with one label containing a literal period.
	const scopeOffset = 12 + 1 + EncodedNameLength
	const twoLabelSize = len("\x03LAB\x03ONE")
	malformed := append(slices.Clone(valid[:scopeOffset]), "\x07LAB.ONE"...)
	malformed = append(malformed, valid[scopeOffset+twoLabelSize:]...)
	if err := conn.SetDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(malformed); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(reply[:]); err == nil {
		t.Fatalf("literal period in one scope label received a %d-byte reply for the two-label scope", n)
	} else {
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatalf("malformed scope: %v", err)
		}
	}
}
