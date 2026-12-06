package gssapi

import (
	"bytes"
	"encoding/binary"
	"testing"

	kerbcrypto "github.com/TheManticoreProject/Manticore/network/kerberos/v5/crypto"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/iana"
)

func TestAuthenticatedDCEWrapExFields(t *testing.T) {
	const etype = iana.ETypeAES128CTSHMACSHA196
	const peerFlags = flagSentByAcceptor | flagSealed | flagAcceptorSubkey
	key := bytes.Repeat([]byte{0x42}, 16)
	prefix, data, suffix := []byte("first"), []byte("body"), []byte("final")
	for _, tt := range []struct {
		name     string
		flags    byte
		filler   byte
		ec       int
		rrc      int
		outerSeq uint64
		valid    bool
	}{
		{"unknown flags ignored", peerFlags | 0x80, 0xff, 16, 28, 1, true},
		{"non-default positive EC", peerFlags, 0xff, 9, 28, 1, true},
		{"zero EC", peerFlags, 0xff, 0, 28, 1, false},
		{"wrong rotation", peerFlags, 0xff, 16, 27, 1, false},
		{"wrong filler", peerFlags, 0, 16, 28, 1, false},
		{"missing subkey flag", peerFlags &^ flagAcceptorSubkey, 0xff, 16, 28, 1, false},
		{"missing seal flag", peerFlags &^ flagSealed, 0xff, 16, 28, 1, false},
		{"wrong direction flag", peerFlags &^ flagSentByAcceptor, 0xff, 16, 28, 1, false},
		{"bad external sequence", peerFlags, 0xff, 16, 28, 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			receiver := newTestContext(1)
			receiver.SubKey, receiver.SubKeyEType, receiver.acceptorSubkey = key, etype, true
			hdr := wrapHeader(tt.flags, 1)
			hdr[3] = tt.filler
			binary.BigEndian.PutUint16(hdr[4:6], uint16(tt.ec))
			plain := append(append(bytes.Clone(data), make([]byte, tt.ec)...), hdr...)
			encrypted, err := kerbcrypto.EncryptAESWithSignOnly(etype, key, kgUsageAcceptorSeal, plain, len(data), prefix, suffix)
			if err != nil {
				t.Fatal(err)
			}
			rotated := rotateRight(encrypted, tt.rrc+tt.ec)
			authLen := len(rotated) - len(data)
			binary.BigEndian.PutUint16(hdr[6:8], uint16(tt.rrc))
			binary.BigEndian.PutUint64(hdr[8:16], tt.outerSeq)
			token := append(hdr, rotated[:authLen]...)
			got, err := receiver.UnsealWithSignOnly(prefix, rotated[authLen:], suffix, token)
			if tt.valid && (err != nil || !bytes.Equal(got, data)) {
				t.Fatalf("valid encrypted and authenticated token refused: %v", err)
			}
			if !tt.valid && err == nil {
				t.Fatal("accepted malformed token")
			}
		})
	}
}
