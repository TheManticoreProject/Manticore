package ldap

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

const startTLSFixtureOID = "1.3.6.1.4.1.1466.20037"

type startTLSReply struct {
	result        int64
	resultBytes   []byte
	idDelta       int64
	operation     ber.Tag
	name          string
	value         bool
	continueTLS   bool
	untrustedCert bool
	wideLength    bool
}

func TestStartTLSCompletesBeforePasswordBind(t *testing.T) {
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	tests := []struct {
		name  string
		reply startTLSReply
		want  string
	}{
		{name: "TLS before bind", reply: startTLSReply{continueTLS: true, name: startTLSFixtureOID}},
		{name: "optional response name", reply: startTLSReply{continueTLS: true}},
		{name: "wide definite response length", reply: startTLSReply{continueTLS: true, wideLength: true}},
		{name: "certificate verification", reply: startTLSReply{continueTLS: true, untrustedCert: true}, want: "x509: certificate signed by unknown authority"},
		{name: "refused upgrade", reply: startTLSReply{result: ldap.LDAPResultUnavailable}, want: "Unavailable"},
		{name: "wrong message ID", reply: startTLSReply{idDelta: 1}, want: "StartTLS response"},
		{name: "wrong operation", reply: startTLSReply{operation: ldap.ApplicationBindResponse}, want: "StartTLS response"},
		{name: "wrong response name", reply: startTLSReply{name: "1.2.3"}, want: "StartTLS response"},
		{name: "response value", reply: startTLSReply{value: true}, want: "StartTLS response"},
		{name: "invalid result code", reply: startTLSReply{result: 65536}, want: "StartTLS response"},
		{name: "empty result code", reply: startTLSReply{resultBytes: []byte{}}, want: "StartTLS response"},
		{name: "overlong result code", reply: startTLSReply{resultBytes: make([]byte, 9)}, want: "StartTLS response"},
		{name: "padded result code", reply: startTLSReply{resultBytes: []byte{0, 0}}, want: "StartTLS response"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			served := make(chan error, 1)
			go func() { served <- serveStartTLSFixture(listener, fixture.TLS.Clone(), tt.reply) }()
			creds, err := credentials.NewCredentials("LAB", "alice", "fixture-password", "")
			if err != nil {
				t.Fatal(err)
			}
			session, err := NewSession("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, creds, false, false)
			if err != nil {
				t.Fatal(err)
			}
			// Run the same wire regression against earlier clients without the option.
			if starter, ok := any(session).(interface{ SetStartTLS(bool) }); ok {
				starter.SetStartTLS(true)
			}
			session.SetTLSSkipVerify(!tt.reply.untrustedCert)
			ok, err := session.Connect()
			if ok {
				session.Close()
			}
			if tt.want == "" {
				if !ok || err != nil {
					t.Fatalf("StartTLS password bind failed: %v", err)
				}
			} else if ok || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got ok=%v, error %v, want %q", ok, err, tt.want)
			}
			select {
			case err := <-served:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("LDAP fixture did not finish")
			}
		})
	}
}

func TestStartTLSRejectsRequestedKerberosProtection(t *testing.T) {
	tests := []struct {
		name     string
		setLayer func(*Session)
	}{
		{"signing", (*Session).SetGSSAPISigning},
		{"sealing", (*Session).SetGSSAPISealing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			dialed := make(chan struct{})
			go func() {
				if conn, err := listener.Accept(); err == nil {
					close(dialed)
					conn.Close()
				}
			}()
			creds, err := credentials.NewCredentials("LAB", "alice", "fixture-password", "")
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewSession("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, creds, false, true)
			if err != nil {
				t.Fatal(err)
			}
			if starter, ok := any(s).(interface{ SetStartTLS(bool) }); ok {
				starter.SetStartTLS(true)
			}
			tt.setLayer(s)
			if ok, err := s.Connect(); ok || err == nil || !strings.Contains(err.Error(), "StartTLS cannot use SASL signing or sealing") {
				t.Errorf("got ok=%v, error %v, want an incompatible-layer error", ok, err)
			}
			select {
			case <-dialed:
				t.Error("dialed the LDAP server before rejecting the incompatible settings")
			default:
			}
		})
	}
}

func serveStartTLSFixture(listener net.Listener, config *tls.Config, reply startTLSReply) error {
	wire, err := listener.Accept()
	if err != nil {
		return err
	}
	defer wire.Close()
	if err := wire.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	message, err := ber.ReadPacket(wire)
	if err != nil {
		return err
	}
	if len(message.Children) != 2 || message.Children[1].Tag != ldap.ApplicationExtendedRequest {
		return errors.New("first cleartext LDAP request was not StartTLS")
	}
	request := message.Children[1]
	if len(request.Children) != 1 || request.Children[0].Tag != 0 || request.Children[0].Data.String() != startTLSFixtureOID {
		return errors.New("incorrect StartTLS request OID or value")
	}
	id, ok := message.Children[0].Value.(int64)
	if !ok || id <= 0 {
		return errors.New("invalid StartTLS request message ID")
	}

	operation := reply.operation
	if operation == 0 {
		operation = ldap.ApplicationExtendedResponse
	}
	var attributes []*ber.Packet
	if reply.name != "" {
		attributes = append(attributes, ber.NewString(ber.ClassContext, ber.TypePrimitive, 10, reply.name, "responseName"))
	}
	if reply.value {
		attributes = append(attributes, ber.NewString(ber.ClassContext, ber.TypePrimitive, 11, "unexpected", "responseValue"))
	}
	packet := startTLSFixtureResult(id+reply.idDelta, operation, reply.result, reply.resultBytes, attributes...)
	response := packet.Bytes()
	if reply.wideLength {
		response = binary.BigEndian.AppendUint64([]byte{0x30, 0x88}, uint64(packet.Data.Len()))
		response = append(response, packet.Data.Bytes()...)
	}
	if _, err := wire.Write(response); err != nil {
		return err
	}
	if !reply.continueTLS {
		var next [1]byte
		if _, err := wire.Read(next[:]); !errors.Is(err, io.EOF) {
			return fmt.Errorf("connection continued after rejected StartTLS: %v", err)
		}
		return nil
	}

	secured := tls.Server(wire, config)
	if err := secured.Handshake(); err != nil {
		if reply.untrustedCert {
			return nil
		}
		return err
	}
	if reply.untrustedCert {
		return errors.New("client accepted an untrusted StartTLS certificate")
	}
	message, err = ber.ReadPacket(secured)
	if err != nil {
		return err
	}
	if len(message.Children) != 2 || message.Children[1].Tag != ldap.ApplicationBindRequest {
		return errors.New("first protected LDAP request was not the password bind")
	}
	bind := message.Children[1]
	if len(bind.Children) != 3 || bind.Children[1].Value != "alice@LAB" ||
		bind.Children[2].ClassType != ber.ClassContext || bind.Children[2].Tag != 0 ||
		bind.Children[2].Data.String() != "fixture-password" {
		return errors.New("incorrect credentials in the protected LDAP bind")
	}
	id, ok = message.Children[0].Value.(int64)
	if !ok || id <= 0 {
		return errors.New("invalid protected bind message ID")
	}
	if _, err := secured.Write(startTLSFixtureResult(id, ldap.ApplicationBindResponse, ldap.LDAPResultSuccess, nil).Bytes()); err != nil {
		return err
	}
	message, err = ber.ReadPacket(secured)
	if err != nil {
		return err
	}
	if len(message.Children) != 2 || message.Children[1].Tag != ldap.ApplicationUnbindRequest {
		return errors.New("LDAP connection did not unbind over TLS")
	}
	return nil
}

func startTLSFixtureResult(id int64, operation ber.Tag, code int64, rawCode []byte, attributes ...*ber.Packet) *ber.Packet {
	packet := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAPMessage")
	packet.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, "messageID"))
	result := ber.Encode(ber.ClassApplication, ber.TypeConstructed, operation, nil, "LDAPResult")
	codeField := ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, code, "resultCode")
	if rawCode != nil {
		codeField.Data.Reset()
		codeField.Data.Write(rawCode)
	}
	result.AppendChild(codeField)
	result.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "matchedDN"))
	result.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "diagnosticMessage"))
	for _, attribute := range attributes {
		result.AppendChild(attribute)
	}
	packet.AppendChild(result)
	return packet
}
