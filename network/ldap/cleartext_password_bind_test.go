package ldap

import (
	"net"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestConnectRejectsCleartextPasswordBind(t *testing.T) {
	server := newBindRejecter(t)
	defer server.listener.Close()
	creds, err := credentials.NewCredentials("LAB", "alice", "test-password", "")
	if err != nil {
		t.Fatal(err)
	}
	session, err := NewSession("127.0.0.1", server.listener.Addr().(*net.TCPAddr).Port, creds, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := session.Connect()
	select {
	case <-server.bindName:
		t.Fatal("plain LDAP server received a password bind")
	default:
	}
	if ok || err == nil || !strings.Contains(err.Error(), "simple LDAP password bind requires TLS") {
		t.Fatalf("expected refusal of the cleartext password bind, got ok=%v err=%v", ok, err)
	}
}
