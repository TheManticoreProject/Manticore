package nbns

import (
	"fmt"
	"net"
	"slices"
	"testing"
	"time"
)

func TestNodeStatusNameOrder(t *testing.T) {
	nameServer := NewNetBIOSNameServer(false)
	want := []NodeName{
		{Name: "FILES", Suffix: 0x00, Flags: NameFlagActive},
		{Name: "FILES", Suffix: 0x20, Flags: NameFlagActive},
		{Name: "OPS", Suffix: 0x1e, Flags: NameFlagActive | NameFlagGroup},
	}
	for i := len(want) - 1; i >= 0; i-- {
		entry := want[i]
		nameType := Unique
		if entry.IsGroup() {
			nameType = Group
		}
		name := fmt.Sprintf("%-15s%c", entry.Name, entry.Suffix)
		if err := nameServer.RegisterName(name, "", nameType, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
			t.Fatalf("RegisterName(%q): %v", name, err)
		}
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
	client := &Client{Timeout: time.Second, Retransmit: 1}
	for i := range 24 {
		result, err := client.NodeStatus(server.conn.LocalAddr().String())
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		if !slices.Equal(result.Names, want) {
			t.Fatalf("request %d: names = %+v, want %+v", i+1, result.Names, want)
		}
	}
}

func TestNodeStatusNameOrderAtCountLimit(t *testing.T) {
	nameServer := NewNetBIOSNameServer(false)
	const maxNames = 255
	for i := maxNames + 1; i >= 0; i-- {
		name := fmt.Sprintf("NODE%03d", i)
		if err := nameServer.RegisterName(name, "", Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
			t.Fatalf("RegisterName(%q): %v", name, err)
		}
	}

	handler := NewPacketHandler(nameServer)
	handler.EnableNodeStatus(nil)
	var request NBNSPacket
	if _, err := request.Unmarshal(buildNodeStatusRequest(1)); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		var response NBNSPacket
		handler.dispatch(&request, &response, nil)
		if len(response.Answers) != 1 {
			t.Fatalf("request %d: %d answers, want 1", i+1, len(response.Answers))
		}
		result, err := parseNodeStatusRData(response.Answers[0].RData)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		if len(result.Names) != maxNames {
			t.Fatalf("request %d: %d names, want %d", i+1, len(result.Names), maxNames)
		}
		for j, entry := range result.Names {
			want := NodeName{Name: fmt.Sprintf("NODE%03d", j), Suffix: 0x20, Flags: NameFlagActive}
			if entry != want {
				t.Fatalf("request %d: entry %d = %+v, want %+v", i+1, j, entry, want)
			}
		}
	}
}
