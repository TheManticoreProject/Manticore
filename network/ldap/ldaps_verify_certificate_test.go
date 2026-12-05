package ldap

import (
	"crypto/tls"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestLDAPSVerifiesCertificateByDefault(t *testing.T) {
	// Reuse httptest's untrusted certificate with a listener that speaks LDAP.
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	creds, err := credentials.NewCredentials("LAB", "alice", "test-password", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, skipVerify := range []bool{false, true} {
		name := "default"
		if skipVerify {
			name = "explicit opt-out"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := tls.Listen("tcp", "127.0.0.1:0", fixture.TLS.Clone())
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			server := &bindRejecter{
				listener: listener,
				done:     make(chan struct{}),
				bindName: make(chan string, 1),
			}
			go server.serve()

			session, err := NewSession("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, creds, true, false)
			if err != nil {
				t.Fatal(err)
			}
			if skipVerify {
				session.SetTLSSkipVerify(true)
			}
			ok, err := session.Connect()
			if ok || err == nil {
				t.Fatalf("expected TLS or bind rejection, got ok=%v err=%v", ok, err)
			}
			select {
			case <-server.done:
			case <-time.After(5 * time.Second):
				t.Fatal("server connection stayed open after rejection")
			}
			if skipVerify {
				select {
				case name := <-server.bindName:
					if name != "alice@LAB" {
						t.Fatalf("bind name = %q, want alice@LAB", name)
					}
				default:
					t.Fatalf("explicit opt-out did not reach LDAP bind: %v", err)
				}
				return
			}
			select {
			case <-server.bindName:
				t.Fatal("sent LDAP credentials to a server with an untrusted certificate")
			default:
			}
			if !strings.Contains(err.Error(), "x509: certificate signed by unknown authority") {
				t.Fatalf("expected rejection of the untrusted certificate, got %v", err)
			}
		})
	}
}
