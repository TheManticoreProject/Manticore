package nbns

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"
	"time"
)

func TestDirectedRecursiveNameErrorWireFormat(t *testing.T) {
	// Directed query captured on Windows Server 2025.
	request, err := hex.DecodeString("0f770100000100000000000020464b464b434e4648454a454f4644434e444344434441444343414341434143410000200001")
	if err != nil {
		t.Fatal(err)
	}
	// The response uses the captured NULL-record layout with RA clear because
	// the local name table does not provide recursive resolution.
	want, err := hex.DecodeString("0f778503000000000000000020464b464b434e4648454a454f4644434e4443444344414443434143414341434100000a0001000000000000")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("UDP", func(t *testing.T) {
		server, err := NewUDPServer("127.0.0.1:0", NewNetBIOSNameServer(false))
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
		if err := peer.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.Write(request); err != nil {
			t.Fatal(err)
		}
		var buffer [MaxUDPSize]byte
		n, err := peer.Read(buffer[:])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buffer[:n], want) {
			t.Errorf("negative reply = %x, want %x", buffer[:n], want)
		}
		owners, matched, err := parseNameQueryResponse(buffer[:n], 0x0f77)
		if err != nil || !matched || owners == nil || len(owners) != 0 {
			t.Errorf("negative lookup returned %v, %v, %v, want an empty result", owners, matched, err)
		}
	})

	t.Run("TCP", func(t *testing.T) {
		server, err := NewTCPServer("127.0.0.1:0", NewNetBIOSNameServer(false))
		if err != nil {
			t.Fatal(err)
		}
		reply, err := server.handleMessage(request)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(reply, want) {
			t.Errorf("negative reply = %x, want %x", reply, want)
		}

		for _, tc := range []struct {
			name  string
			field int
			value uint16
		}{
			{name: "nonrecursive", field: 2, value: OpNameQuery},
			{name: "broadcast flag", field: 2, value: FlagBroadcast | FlagRecursion},
			{name: "node status type", field: len(request) - 4, value: QuestionTypeNBSTAT},
			{name: "other class", field: len(request) - 2, value: 3},
		} {
			t.Run(tc.name, func(t *testing.T) {
				query := bytes.Clone(request)
				binary.BigEndian.PutUint16(query[tc.field:], tc.value)
				reply, err := server.handleMessage(query)
				if err != nil {
					t.Fatal(err)
				}
				want := []byte{0x0f, 0x77, 0x84, 0x03, 0, 0, 0, 0, 0, 0, 0, 0}
				if !bytes.Equal(reply, want) {
					t.Errorf("reply = %x, want %x", reply, want)
				}
			})
		}
	})
}
