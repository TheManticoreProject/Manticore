package ldap

import (
	"bytes"
	"fmt"
	"io"
	"math"

	ber "github.com/go-asn1-ber/asn1-ber"
)

// Match the BER decoder's limit of eight octets for a definite long-form
// length, plus the single-octet tag and initial length octet.
const ldapBERMaxHeaderSize = 10

// readLDAPResponse reads one bounded BindResponse or ExtendedResponse without
// consuming the data that follows it. Validate the BER framing before decoding
// because the BER decoder recursively constructs and copies packet contents.
func readLDAPResponse(reader io.Reader, limit int) (*ber.Packet, error) {
	var header [ldapBERMaxHeaderSize]byte
	width, length, err := readLDAPBERHeader(reader, &header, limit)
	if err != nil {
		return nil, err
	}
	if header[0] != 0x30 || length > limit-width {
		return nil, fmt.Errorf("invalid LDAP response envelope")
	}
	wire := make([]byte, width+length)
	copy(wire, header[:width])
	if _, err := io.ReadFull(reader, wire[width:]); err != nil {
		return nil, err
	}
	if err := checkLDAPBERContent(wire[width:], 1); err != nil {
		return nil, err
	}
	return ber.ReadPacket(bytes.NewReader(wire))
}

// RFC 4511 section 5.1 restricts LDAP BER to definite lengths. The message,
// operation, referrals, and controls use low-number BER tags.
func readLDAPBERHeader(reader io.Reader, header *[ldapBERMaxHeaderSize]byte, limit int) (width, length int, err error) {
	if _, err := io.ReadFull(reader, header[:2]); err != nil {
		return 0, 0, err
	}
	if header[0]&0x1f == 0x1f {
		return 0, 0, fmt.Errorf("unexpected high LDAP BER tag")
	}
	first := header[1]
	if first < 0x80 {
		return 2, int(first), nil
	}
	count := int(first & 0x7f)
	if count == 0 {
		return 0, 0, fmt.Errorf("indefinite LDAP BER length")
	}
	if count > len(header)-2 {
		return 0, 0, fmt.Errorf("oversized LDAP BER length")
	}
	width = count + 2
	if _, err := io.ReadFull(reader, header[2:width]); err != nil {
		return 0, 0, err
	}
	var value uint64
	for _, octet := range header[2:width] {
		value = value<<8 | uint64(octet)
	}
	if value > uint64(limit) {
		return 0, 0, fmt.Errorf("oversized LDAP BER length")
	}
	return width, int(value), nil
}

func checkLDAPBERContent(content []byte, depth int) error {
	// LDAPMessage -> Controls -> Control -> primitive is the longest path.
	const maxDepth = 3
	children := bytes.NewReader(content)
	var header [ldapBERMaxHeaderSize]byte
	for children.Len() != 0 {
		if depth > maxDepth {
			return fmt.Errorf("LDAP response nesting exceeds the protocol structure")
		}
		_, length, err := readLDAPBERHeader(children, &header, children.Len())
		if err != nil {
			return err
		}
		if length > children.Len() {
			return io.ErrUnexpectedEOF
		}
		if header[0]&0x20 != 0 {
			start := len(content) - children.Len()
			if err := checkLDAPBERContent(content[start:start+length], depth+1); err != nil {
				return err
			}
		}
		_, _ = children.Seek(int64(length), io.SeekCurrent)
	}
	return nil
}

func parseLDAPResponse(packet *ber.Packet, messageID int64, tag ber.Tag, operation string) (*ber.Packet, uint16, error) {
	sequence := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypeConstructed, Tag: ber.TagSequence}
	controls := ber.Identifier{ClassType: ber.ClassContext, TagType: ber.TypeConstructed, Tag: 0}
	if packet.Identifier != sequence || len(packet.Children) < 2 || len(packet.Children) > 3 ||
		len(packet.Children) == 3 && packet.Children[2].Identifier != controls {
		return nil, 0, fmt.Errorf("invalid %s envelope", operation)
	}
	integer := ber.Identifier{ClassType: ber.ClassUniversal, TagType: ber.TypePrimitive, Tag: ber.TagInteger}
	id := packet.Children[0]
	if value, ok := id.Value.(int64); id.Identifier != integer || !ok || value != messageID {
		return nil, 0, fmt.Errorf("invalid %s message ID", operation)
	}
	expected := ber.Identifier{ClassType: ber.ClassApplication, TagType: ber.TypeConstructed, Tag: tag}
	result := packet.Children[1]
	if result.Identifier != expected || len(result.Children) < 3 {
		return nil, 0, fmt.Errorf("invalid %s operation", operation)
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
		return nil, 0, fmt.Errorf("invalid %s result", operation)
	}
	return result, uint16(code), nil
}
