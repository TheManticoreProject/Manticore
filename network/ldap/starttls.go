package ldap

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

const startTLSOID = "1.3.6.1.4.1.1466.20037"

func (s *Session) dialTransport() (net.Conn, *x509.Certificate, error) {
	host := s.host
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	address := net.JoinHostPort(host, strconv.Itoa(s.port))
	config := &tls.Config{ServerName: host, InsecureSkipVerify: s.tlsSkipVerify}
	var secured *tls.Conn
	if s.useldaps {
		var err error
		secured, err = tls.DialWithDialer(&net.Dialer{Timeout: ldap.DefaultTimeout}, "tcp", address, config)
		if err != nil {
			return nil, nil, fmt.Errorf("error connecting to LDAPS server: %w", err)
		}
	} else {
		raw, err := net.DialTimeout("tcp", address, ldap.DefaultTimeout)
		if err != nil {
			return nil, nil, fmt.Errorf("error connecting to LDAP server: %w", err)
		}
		if !s.startTLS {
			return raw, nil, nil
		}
		secured, err = upgradeLDAPTLS(raw, config)
		if err != nil {
			raw.Close()
			return nil, nil, fmt.Errorf("LDAP StartTLS upgrade: %w", err)
		}
	}
	certs := secured.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return secured, nil, nil
	}
	return secured, certs[0], nil
}

// upgradeLDAPTLS negotiates TLS before the asynchronous LDAP reader starts.
// The caller closes the underlying connection if the upgrade fails.
func upgradeLDAPTLS(raw net.Conn, config *tls.Config) (*tls.Conn, error) {
	if err := raw.SetDeadline(time.Now().Add(ldap.DefaultTimeout)); err != nil {
		return nil, err
	}
	const messageID int64 = 1
	message := ber.NewSequence("LDAPMessage")
	message.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, messageID, "messageID"))
	request := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationExtendedRequest, nil, "StartTLS")
	request.AppendChild(ber.NewString(ber.ClassContext, ber.TypePrimitive, 0, startTLSOID, "requestName"))
	message.AppendChild(request)
	wire := message.Bytes()
	n, err := raw.Write(wire)
	if err != nil {
		return nil, err
	}
	if n != len(wire) {
		return nil, io.ErrShortWrite
	}

	// Read just the response, leaving subsequent bytes for the TLS handshake.
	const maxStartTLSReply = 64 * 1024
	response, err := ber.ReadPacket(io.LimitReader(raw, maxStartTLSReply))
	if err != nil {
		return nil, fmt.Errorf("read StartTLS response: %w", err)
	}
	if err := checkStartTLSResponse(response, messageID); err != nil {
		return nil, err
	}
	secured := tls.Client(raw, config)
	if err := secured.Handshake(); err != nil {
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return secured, nil
}

func checkStartTLSResponse(packet *ber.Packet, messageID int64) error {
	const invalidResponse = "invalid LDAP StartTLS response"
	sequence := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypeConstructed, Tag: ber.TagSequence}
	controls := ber.Identifier{ClassType: ber.ClassContext, TagType: ber.TypeConstructed, Tag: 0}
	if packet.Identifier != sequence || len(packet.Children) < 2 || len(packet.Children) > 3 ||
		len(packet.Children) == 3 && packet.Children[2].Identifier != controls {
		return fmt.Errorf("%s envelope", invalidResponse)
	}
	integer := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypePrimitive, Tag: ber.TagInteger}
	id := packet.Children[0]
	if value, ok := id.Value.(int64); id.Identifier != integer || !ok || value != messageID {
		return fmt.Errorf("%s message ID", invalidResponse)
	}
	extended := ber.Identifier{ClassType: ber.ClassApplication, TagType: ber.TypeConstructed, Tag: ldap.ApplicationExtendedResponse}
	result := packet.Children[1]
	if result.Identifier != extended || len(result.Children) < 3 {
		return fmt.Errorf("%s operation", invalidResponse)
	}
	codeField := result.Children[0]
	code, ok := codeField.Value.(int64)
	rawCode := codeField.ByteValue
	// The BER decoder discards parse errors for ENUMERATED values. Success
	// must be encoded as zero, never as an empty or overlong integer.
	validEncoding := len(rawCode) >= 1 && len(rawCode) <= 3 &&
		(len(rawCode) == 1 || rawCode[0] != 0 || rawCode[1]&0x80 != 0)
	enumerated := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypePrimitive, Tag: ber.TagEnumerated}
	octets := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypePrimitive, Tag: ber.TagOctetString}
	if codeField.Identifier != enumerated || !ok || !validEncoding || code < 0 || code > math.MaxUint16 ||
		result.Children[1].Identifier != octets || result.Children[2].Identifier != octets {
		return fmt.Errorf("%s result", invalidResponse)
	}
	if err := ldap.GetLDAPError(packet); err != nil {
		return err
	}
	// RFC 4511 section 4.14.2 allows an optional responseName and no responseValue.
	name := ber.Identifier{ClassType: ber.ClassContext, TagType: ber.TypePrimitive, Tag: 10}
	if len(result.Children) > 4 || len(result.Children) == 4 &&
		(result.Children[3].Identifier != name || result.Children[3].Data.String() != startTLSOID) {
		return fmt.Errorf("%s fields", invalidResponse)
	}
	return nil
}
