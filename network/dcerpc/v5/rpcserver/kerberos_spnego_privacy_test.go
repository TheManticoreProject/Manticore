package rpcserver

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
)

type kerberosPrivacyPeer interface {
	SealWithSignOnly(prefix, data, suffix []byte) (sealed, token []byte, err error)
	UnsealWithSignOnly(prefix, sealed, suffix, token []byte) ([]byte, error)
}

const aesPrivacyVerifierLen = 76

func TestSPNEGOKerberosPacketPrivacy(t *testing.T) {
	tests := []struct {
		name        string
		tamper      func(frame []byte, stubEnd int)
		verifierPad []byte
		reject      bool
	}{
		{name: "encrypted fragmented exchange and rejected replay"},
		{name: "zero extended verifier allocation", verifierPad: []byte{0, 0, 0, 0}},
		{name: "nonzero extra verifier bytes", verifierPad: []byte{0, 1, 0, 0}, reject: true},
		{name: "tampered clear allocation hint", tamper: func(frame []byte, _ int) { frame[pdu.HeaderSize] ^= 1 }},
		{name: "tampered ciphertext", tamper: func(frame []byte, _ int) { frame[pdu.HeaderSize+8] ^= 1 }},
		{name: "tampered clear security trailer", tamper: func(frame []byte, stubEnd int) { frame[stubEnd+3] ^= 1 }},
		{name: "unsealed token", tamper: func(frame []byte, stubEnd int) { frame[stubEnd+pdu.SecTrailerSize+2] &^= 2 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := &stubService{answer: bytes.Repeat([]byte("private reply "), 69)}
			association, initiator, trailer := establishSPNEGOKerberosIntegrity(t, service, kerberosIntegrityBind{
				bare: true, mic: true, level: pdu.AuthLevelPktPrivacy, extraFlags: gssapi.GSSConfFlag,
			})
			peer, ok := any(initiator).(kerberosPrivacyPeer)
			if !ok {
				t.Fatal("Kerberos client cannot seal a stub with authenticated cleartext")
			}
			stub := []byte("private argument!")
			first := privateKerberosRequest(t, peer, trailer, stub[:1], pdu.PFCFirstFrag, nil)
			reply, err := association.Handle(first)
			if err != nil || len(reply) != 0 || service.callCount() != 0 {
				t.Fatalf("the first sealed fragment was not held for reassembly: %v", err)
			}
			finalStub := appendTestRPCPresentationVerification(t, stub[1:], "")
			final := privateKerberosRequest(t, peer, trailer, finalStub, pdu.PFCLastFrag, test.verifierPad)
			if test.tamper != nil {
				test.tamper(final, len(final)-pdu.SecTrailerSize-aesPrivacyVerifierLen)
			}
			reply, err = association.Handle(final)
			if test.tamper != nil || test.reject {
				if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
					t.Fatalf("Kerberos privacy dispatched a tampered request: %v", err)
				}
				return
			}
			if err != nil || service.callCount() != 1 || !bytes.Equal(service.lastStub, stub) {
				t.Fatalf("the service did not receive the reassembled plaintext: %v", err)
			}
			fragments := splitPDUs(t, reply)
			if len(fragments) < 2 {
				t.Fatal("expected more than one sealed response fragment")
			}
			var plaintext []byte
			for _, fragment := range fragments {
				if len(fragment) > 504 || pdu.PacketType(fragment[2]) != pdu.PacketTypeResponse {
					t.Fatalf("unexpected sealed response fragment of %d bytes", len(fragment))
				}
				verifier, token, err := pdu.ExtractAuthVerifier(fragment)
				if err != nil || verifier == nil || len(token) != aesPrivacyVerifierLen || verifier.AuthType != trailer.AuthType ||
					verifier.AuthLevel != trailer.AuthLevel || verifier.AuthContextID != trailer.AuthContextID {
					t.Fatalf("response lacked the correct privacy verifier: %v", err)
				}
				stubEnd := len(fragment) - len(token) - pdu.SecTrailerSize
				ciphertext := fragment[pdu.HeaderSize+8 : stubEnd]
				clear, err := peer.UnsealWithSignOnly(fragment[:pdu.HeaderSize+8], ciphertext, fragment[stubEnd:stubEnd+pdu.SecTrailerSize], token)
				if err != nil || bytes.Equal(clear, ciphertext) || len(clear) < int(verifier.AuthPadLength) {
					t.Fatalf("response did not authenticate and encrypt its stub: %v", err)
				}
				plaintext = append(plaintext, clear[:len(clear)-int(verifier.AuthPadLength)]...)
			}
			if !bytes.Equal(plaintext, service.answer) {
				t.Fatal("sealed response fragments yielded the wrong plaintext")
			}
			reply, err = association.Handle(first)
			if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != 1 {
				t.Fatalf("Kerberos privacy dispatched a replayed fragment: %v", err)
			}
		})
	}
}

func privateKerberosRequest(t *testing.T, peer kerberosPrivacyPeer, trailer pdu.SecTrailer, stub []byte, flags pdu.PFCFlags, verifierPad []byte) []byte {
	t.Helper()
	trailer.AuthPadLength = uint8((16 - len(stub)%16) % 16)
	padded := append(bytes.Clone(stub), make([]byte, trailer.AuthPadLength)...)
	frame := callRequest(t, 12, 0, padded)
	frame[3] = byte(flags)
	allocated := aesPrivacyVerifierLen + len(verifierPad)
	binary.LittleEndian.PutUint16(frame[8:10], uint16(len(frame)+pdu.SecTrailerSize+allocated))
	binary.LittleEndian.PutUint16(frame[10:12], uint16(allocated))
	stubStart := pdu.HeaderSize + 8
	suffix := trailer.Marshal()
	sealed, token, err := peer.SealWithSignOnly(frame[:stubStart], padded, suffix)
	if err != nil || len(token) != aesPrivacyVerifierLen || len(sealed) != len(padded) || bytes.Equal(sealed, padded) {
		t.Fatalf("client did not produce the expected AES privacy token: %v", err)
	}
	copy(frame[stubStart:], sealed)
	frame = append(frame, suffix...)
	frame = append(frame, token...)
	return append(frame, verifierPad...)
}
