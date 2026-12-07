package nbns

import (
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNodeStatusEchoesRegisteredAsteriskName(t *testing.T) {
	for _, name := range []string{"*EXTRA", "*"} {
		t.Run(name, func(t *testing.T) {
			testNodeStatusAsteriskName(t, name)
		})
	}
}

func testNodeStatusAsteriskName(t *testing.T, name string) {
	t.Helper()
	const scope = "LAB.ONE"
	const transactionID = 0x2238
	nameServer := NewNetBIOSNameServer(false)
	if err := nameServer.RegisterName(name, scope, Unique, net.IPv4(127, 0, 0, 1), time.Hour); err != nil {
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
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	request := nodeStatusOwnershipRequest(t, transactionID, "X"+name[1:], scope)
	// Put the asterisk on the wire independently of the answer encoder.
	copy(request[13:15], "CK")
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
	if response.Header.TransactionID != transactionID || len(response.Answers) != 1 {
		t.Fatalf("unexpected NBSTAT reply header: %+v", response.Header)
	}
	answer := response.Answers[0]
	if answer.Name.Name != name || answer.Name.ScopeID != scope {
		t.Errorf("reply name = %q in scope %q, want %q in %s", answer.Name.Name, answer.Name.ScopeID, name, scope)
	}
	questionName := request[12 : len(request)-4]
	if !slices.Equal(reply[12:12+len(questionName)], questionName) {
		t.Errorf("reply name bytes = %x, want %x", reply[12:12+len(questionName)], questionName)
	}
	result, err := parseNodeStatusRData(answer.RData)
	if err != nil || len(result.Names) != 1 || result.Names[0].Name != name {
		t.Fatalf("unexpected RDATA: %+v, error=%v", result, err)
	}
}

func TestMarshalAsteriskPrefixedNameRejectsOversize(t *testing.T) {
	name := &NetBIOSName{Name: "*" + strings.Repeat("X", NetBIOSNameLength), ScopeID: "LAB.ONE"}
	if encoded, err := marshalName(name); err == nil {
		t.Fatalf("oversized name encoded as %x", encoded)
	}
}
