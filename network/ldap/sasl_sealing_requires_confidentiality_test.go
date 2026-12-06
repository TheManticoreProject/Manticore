package ldap

import (
	"bytes"
	"encoding/binary"
	"testing"

	kerbcrypto "github.com/TheManticoreProject/Manticore/network/kerberos/v5/crypto"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/iana"
)

func TestSASLSealingRejectsSignedOnlyRecord(t *testing.T) {
	key := bytes.Repeat([]byte{0x33}, 32)
	etype := iana.ETypeAES256CTSHMACSHA196
	message := []byte("ldap-record-in-clear")
	header := make([]byte, 16)
	// RFC 4121 Wrap token from the acceptor, with the Sealed flag clear.
	copy(header, []byte{0x05, 0x04, 0x01, 0xff})
	binary.BigEndian.PutUint64(header[8:], 3)
	checksumType, ok := kerbcrypto.ChecksumTypeForEType(etype)
	if !ok {
		t.Fatal("missing checksum type")
	}
	const acceptorWrapKeyUsage = 22 // RFC 4121 §2
	checksumInput := append(bytes.Clone(message), header...)
	checksum, err := kerbcrypto.GetChecksum(checksumType, key, acceptorWrapKeyUsage, checksumInput)
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint16(header[4:6], uint16(len(checksum)))
	token := append(append(header, message...), checksum...)

	t.Run("signing accepts integrity-only records", func(t *testing.T) {
		cipher := &gssSASLCipher{ctx: &gssapi.SecContext{SessionKey: key, SessionEType: etype}}
		plaintext, err := cipher.unwrap(token)
		if err != nil || !bytes.Equal(plaintext, message) {
			t.Fatalf("signing must accept integrity-only token: %q, %v", plaintext, err)
		}
	})
	t.Run("sealing rejects integrity-only records", func(t *testing.T) {
		cipher := &gssSASLCipher{ctx: &gssapi.SecContext{SessionKey: key, SessionEType: etype}, seal: true}
		plaintext, err := cipher.unwrap(token)
		if err == nil || plaintext != nil {
			t.Fatalf("sealing accepted a signed-only message: %q, %v", plaintext, err)
		}
	})
}
