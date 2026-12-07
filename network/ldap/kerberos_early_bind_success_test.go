package ldap

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

// The dependency still runs its real bind loop. Only the Kerberos token
// exchange is stubbed so the test needs neither a KDC nor a service key.
type earlySuccessGSSClient struct {
	nativeGSSAPIClient
}

func (c *earlySuccessGSSClient) InitSecContextWithOptions(_ string, token []byte, _ []int) ([]byte, bool, error) {
	switch string(token) {
	case "":
		return []byte("AP-REQ"), true, nil
	case "AP-REP":
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("unexpected GSS token %q", token)
	}
}

func (c *earlySuccessGSSClient) DeleteSecContext() error { return nil }

func TestKerberosBindRejectsMissingRequiredSecurityLayer(t *testing.T) {
	for _, test := range []struct {
		name      string
		tls       bool
		setLayer  func(*Session)
		wantError bool
	}{
		{name: "default TCP sealing", wantError: true},
		{name: "explicit TLS signing", tls: true, setLayer: (*Session).SetGSSAPISigning, wantError: true},
		{name: "TLS without an additional layer", tls: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, err := NewSession("127.0.0.1", 389, nil, test.tls, true)
			if err != nil {
				t.Fatal(err)
			}
			if test.setLayer != nil {
				test.setLayer(session)
			}

			raw, peer := net.Pipe()
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			transport := newSASLConn(raw)
			conn := ldap.NewConn(transport, test.tls)
			conn.Start()
			defer conn.Close()

			serverErr := make(chan error, 1)
			go func() { serverErr <- replyWithEarlyLDAPBindSuccess(peer) }()
			client := &earlySuccessGSSClient{nativeGSSAPIClient: nativeGSSAPIClient{desiredLayer: session.gssapiLayer}}
			err = bindKerberos(conn, transport, client, "ldap/fixture.example")
			if err := <-serverErr; err != nil {
				t.Fatalf("fixture failed: %v", err)
			}
			if test.wantError {
				if err == nil || !strings.Contains(err.Error(), "required SASL security layer") {
					t.Fatalf("bind error = %v, want missing required SASL security layer", err)
				}
			} else if err != nil {
				t.Fatalf("TLS-only bind failed: %v", err)
			}
		})
	}
}

func replyWithEarlyLDAPBindSuccess(peer net.Conn) error {
	for _, result := range []int{ldap.LDAPResultSaslBindInProgress, ldap.LDAPResultSuccess} {
		request, err := ber.ReadPacket(peer)
		if err != nil {
			return err
		}
		response := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationBindResponse, nil, "")
		response.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, result, ""))
		response.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", ""))
		response.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", ""))
		if result == ldap.LDAPResultSaslBindInProgress {
			response.AppendChild(ber.NewString(ber.ClassContext, ber.TypePrimitive, 7, "AP-REP", ""))
		}
		message := ber.NewSequence("")
		message.AppendChild(request.Children[0])
		message.AppendChild(response)
		if _, err := peer.Write(message.Bytes()); err != nil {
			return err
		}
	}
	return nil
}
