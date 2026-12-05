package nbns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func nodeStatusOwnershipTable(t *testing.T) *NetBIOSNameServer {
	t.Helper()
	nameServer := NewNetBIOSNameServer(false)
	for _, record := range []struct{ name, scope string }{
		{"HOST", "LAB.ONE"},
		{"OTHER", "LAB.TWO"},
		{"CONFLICT", "LAB.ONE"},
		{fmt.Sprintf("%-15s%c", "HOST", 0x00), "LAB.ZERO"},
	} {
		if err := nameServer.RegisterName(record.name, record.scope, Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := nameServer.MarkNameConflict("CONFLICT", "LAB.ONE"); err != nil {
		t.Fatal(err)
	}
	return nameServer
}

func nodeStatusOwnershipRequest(t *testing.T, id uint16, name, scope string) []byte {
	t.Helper()
	request := NBNSPacket{
		Header:    NBNSHeader{TransactionID: id, Questions: 1},
		Questions: []NBNSQuestion{{Name: &NetBIOSName{Name: name, ScopeID: scope}, Type: QuestionTypeNBSTAT, Class: QuestionClassIn}},
	}
	data, err := request.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNodeStatusRequiresOwnedSpecificNameUDP(t *testing.T) {
	server, err := NewUDPServer("127.0.0.1:0", nodeStatusOwnershipTable(t))
	if err != nil {
		t.Fatal(err)
	}
	server.EnableNodeStatus(nil)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)

	zeroSuffix := fmt.Sprintf("%-15s%c", "HOST", 0x00)
	for _, tc := range []struct {
		label, name, scope string
		wantReply          bool
	}{
		{"owned", "HOST", "lab.One", true},
		{"owned with suffix zero", zeroSuffix, "LAB.ZERO", true},
		{"wildcard", "*", "LAB.ONE", true},
		{"unregistered", "MISSING", "LAB.ONE", false},
		{"other scope", "HOST", "LAB.TWO", false},
		{"different name case", "host", "LAB.ONE", false},
		{"different suffix", zeroSuffix, "LAB.ONE", false},
		{"inactive", "CONFLICT", "LAB.ONE", false},
		{"wildcard prefix", "XEXTRA", "LAB.ONE", false},
		{"space-padded asterisk", "X", "LAB.ONE", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			const transactionID = 0x2235
			request := nodeStatusOwnershipRequest(t, transactionID, tc.name, tc.scope)
			if tc.label == "wildcard prefix" || tc.label == "space-padded asterisk" {
				// Encode the asterisk without applying wildcard padding.
				copy(request[13:15], "CK")
			}
			conn, err := net.DialUDP("udp", nil, server.conn.LocalAddr().(*net.UDPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			deadline := time.Second
			if !tc.wantReply {
				deadline = 150 * time.Millisecond
			}
			if err := conn.SetDeadline(time.Now().Add(deadline)); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(request); err != nil {
				t.Fatal(err)
			}
			var reply [MaxUDPSize]byte
			n, err := conn.Read(reply[:])
			if !tc.wantReply {
				if err == nil {
					t.Fatalf("unowned name received a %d-byte NBSTAT reply", n)
				}
				var timeout net.Error
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result, matched, err := parseNodeStatusResponse(reply[:n], transactionID)
			if err != nil || !matched || len(result.Names) != 1 || result.Names[0].Name != "HOST" {
				t.Fatalf("owned name returned %+v, matched=%v, error=%v", result, matched, err)
			}
		})
	}
}

func TestNodeStatusRequiresOwnedSpecificNameTCP(t *testing.T) {
	server, err := NewTCPServer("127.0.0.1:0", nodeStatusOwnershipTable(t))
	if err != nil {
		t.Fatal(err)
	}
	server.EnableNodeStatus(nil)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	conn, err := net.DialTimeout("tcp", server.listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	unknown := nodeStatusOwnershipRequest(t, 0x2236, "MISSING", "LAB.ONE")
	const knownID = 0x2237
	known := nodeStatusOwnershipRequest(t, knownID, "HOST", "LAB.ONE")
	for _, request := range [][]byte{unknown, known} {
		frame := binary.BigEndian.AppendUint16(nil, uint16(len(request)))
		if _, err := conn.Write(append(frame, request...)); err != nil {
			t.Fatal(err)
		}
	}
	var length [2]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, binary.BigEndian.Uint16(length[:]))
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatal(err)
	}
	if len(reply) < 2 || binary.BigEndian.Uint16(reply) != knownID {
		t.Fatalf("first frame must answer only the owned name, got %x", reply)
	}
	result, matched, err := parseNodeStatusResponse(reply, knownID)
	if err != nil || !matched || len(result.Names) != 1 || result.Names[0].Name != "HOST" {
		t.Fatalf("owned name returned %+v, matched=%v, error=%v", result, matched, err)
	}
}
