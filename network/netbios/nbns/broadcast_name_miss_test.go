package nbns

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

func TestUDPBroadcastNameQueryMissIsSilent(t *testing.T) {
	serverIP := net.IPv4(127, 0, 0, 1)
	names := NewNetBIOSNameServer(false)
	if err := names.RegisterName("PRESENT", "", Unique, serverIP, time.Hour); err != nil {
		t.Fatal(err)
	}
	server, err := NewUDPServer("127.0.0.1:0", names)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)

	peer, err := net.DialUDP("udp4", nil, server.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()

	for _, tc := range []struct {
		name        string
		query       string
		flags       uint16
		transaction uint16
		wantFlags   uint16
	}{
		{name: "broadcast hit", query: "PRESENT", flags: FlagRecursion | FlagBroadcast, transaction: 0x2101, wantFlags: 0x8400},
		{name: "broadcast miss", query: "ABSENT", flags: FlagRecursion | FlagBroadcast, transaction: 0x2102},
		{name: "directed miss", query: "ABSENT", flags: FlagRecursion, transaction: 0x2103, wantFlags: 0x8403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := &NBNSPacket{
				Header: NBNSHeader{TransactionID: tc.transaction, Flags: OpNameQuery | tc.flags, Questions: 1},
				Questions: []NBNSQuestion{{
					Name: &NetBIOSName{Name: tc.query}, Type: QuestionTypeNB, Class: QuestionClassIn,
				}},
			}
			wire, err := request.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			wait := time.Second
			if tc.wantFlags == 0 {
				wait = 200 * time.Millisecond
			}
			if err := peer.SetDeadline(time.Now().Add(wait)); err != nil {
				t.Fatal(err)
			}
			if _, err := peer.Write(wire); err != nil {
				t.Fatal(err)
			}

			var buffer [MaxUDPSize]byte
			n, err := peer.Read(buffer[:])
			if tc.wantFlags == 0 {
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("want no response to the broadcast miss, got %x (read error %v)", buffer[:n], err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var response NBNSPacket
			if _, err := response.Unmarshal(buffer[:n]); err != nil {
				t.Fatal(err)
			}
			if response.Header.TransactionID != tc.transaction || response.Header.Flags != tc.wantFlags {
				t.Fatalf("reply ID/flags = %#04x/%#04x, want %#04x/%#04x",
					response.Header.TransactionID, response.Header.Flags, tc.transaction, tc.wantFlags)
			}
			owners, matched, err := parseNameQueryResponse(buffer[:n], tc.transaction)
			if !matched || err != nil {
				t.Fatalf("parseNameQueryResponse = %v, %v, %v", owners, matched, err)
			}
			if tc.query == "PRESENT" {
				if len(owners) != 1 || !owners[0].Equal(serverIP) {
					t.Errorf("owners = %v, want [%v]", owners, serverIP)
				}
			} else if len(owners) != 0 {
				t.Errorf("owners = %v, want none", owners)
			}
		})
	}
}
