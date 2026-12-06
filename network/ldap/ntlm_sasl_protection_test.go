package ldap

import (
	"bytes"
	"encoding/asn1"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

const ntlmSASLFixturePassword = "test LDAP password"

func TestNTLMSASLProtectsLDAPTraffic(t *testing.T) {
	tests := []struct {
		name      string
		sealed    bool
		alter     string
		wantError string
	}{
		{name: "signed"},
		{name: "sealed", sealed: true},
		{name: "optional-control-and-extension", alter: "extension"},
		{name: "declined-signing", alter: "decline", wantError: "required NTLM protection"},
		{name: "declined-sealing", sealed: true, alter: "decline", wantError: "required NTLM protection"},
		{name: "malformed-bind-result", alter: "result", wantError: "invalid LDAP BindResponse"},
		{name: "tampered-bind-MIC", alter: "mic", wantError: "mechListMIC"},
		{name: "missing-bind-MIC", alter: "no-mic", wantError: "mechListMIC"},
		{name: "padded-completion-state", alter: "padded-state", wantError: "invalid NTLM SPNEGO response"},
		{name: "missing-completion-state", alter: "missing-state", wantError: "invalid NTLM SPNEGO response"},
		{name: "duplicate-completion-state", alter: "duplicate-state", wantError: "invalid NTLM SPNEGO response"},
		{name: "trailing-completion-state-data", alter: "trailing-state-data", wantError: "invalid NTLM SPNEGO response"},
		{name: "indefinite-bind-response", alter: "indefinite", wantError: "indefinite LDAP BER length"},
		{name: "deeply-nested-bind-controls", alter: "deep-controls", wantError: "LDAP response nesting"},
		{name: "tampered-signed-reply", alter: "tamper"},
		{name: "tampered-sealed-reply", sealed: true, alter: "tamper"},
		{name: "empty-protected-reply", sealed: true, alter: "empty-frame"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			served := make(chan error, 1)
			go func() { served <- serveNTLMSASLPeer(listener, tc.sealed, tc.alter) }()
			creds, err := credentials.NewCredentials("LAB", "alice", ntlmSASLFixturePassword, "")
			if err != nil {
				t.Fatal(err)
			}
			session, err := NewSession("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, creds, false, false)
			if err != nil {
				t.Fatal(err)
			}
			session.SetKerberosSPNHostname("dc.lab.example")
			// The same test exercises the original Connect path on clean main.
			if options, ok := any(session).(interface {
				SetNTLMSigning()
				SetNTLMSealing()
			}); ok {
				if tc.sealed {
					options.SetNTLMSealing()
				} else {
					options.SetNTLMSigning()
				}
			}

			ok, err := session.Connect()
			if ok {
				defer session.Close()
			}
			if tc.wantError != "" {
				if ok || err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("Connect() = %v, %v, want %q", ok, err, tc.wantError)
				}
			} else {
				if !ok || err != nil {
					t.Fatalf("protected bind failed: %v", err)
				}
				session.connection.SetTimeout(5 * time.Second)
				request := ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 0, false, "(objectClass=*)", []string{"defaultNamingContext"}, nil)
				_, err = session.connection.Search(request)
				if tc.alter == "tamper" || tc.alter == "empty-frame" {
					if err == nil || !strings.Contains(err.Error(), "signature") {
						t.Fatalf("invalid SASL response returned %v, want signature or frame validation failure", err)
					}
				} else if err != nil {
					t.Fatalf("protected search failed: %v", err)
				}
			}
			if err := <-served; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func serveNTLMSASLPeer(listener *net.TCPListener, sealed bool, alter string) error {
	conn, err := listener.AcceptTCP()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	expected := flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY
	if sealed {
		expected |= flags.NTLMSSP_NEGOTIATE_SEAL
	}
	acceptor := &spnego.AcceptContext{
		TargetName: "LAB",
		CredentialLookup: func(domain, user string) ([16]byte, bool) {
			return nt.NTHash(ntlmSASLFixturePassword), domain == "LAB" && user == "alice"
		},
	}
	id, offer, err := readNTLMSASLFixtureBind(conn)
	if err != nil {
		return err
	}
	if _, err := acceptor.AcceptNegotiateToken(offer); err != nil {
		return err
	}
	const protection = flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_SEAL | flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY
	if requested := acceptor.Negotiate.NegotiateFlags & protection; requested != expected {
		return fmt.Errorf("offered protection = %#x, want %#x", uint32(requested), uint32(expected))
	}
	// With no key exchange, independently consuming a MIC increments the
	// sequence without changing the sealing stream. The Windows interop tests
	// cover the peer that also negotiated key exchange.
	acceptor.Challenge.NegotiateFlags &^= flags.NTLMSSP_NEGOTIATE_KEY_EXCH
	if alter == "decline" {
		if sealed {
			acceptor.Challenge.NegotiateFlags &^= flags.NTLMSSP_NEGOTIATE_SEAL
		} else {
			acceptor.Challenge.NegotiateFlags &^= flags.NTLMSSP_NEGOTIATE_SIGN
		}
	}
	raw, err := acceptor.Challenge.Marshal()
	if err != nil {
		return err
	}
	acceptor.ChallengeMessageBytes = raw
	challenge, err := spnego.CreateNegTokenResp(spnego.NegStateAcceptIncomplete, spnego.NtlmOID, raw)
	if err != nil {
		return err
	}
	reply := func(id, result int64, token, rawCode []byte) error {
		out := startTLSFixtureResult(id, ldap.ApplicationBindResponse, result, rawCode,
			ber.NewString(ber.ClassContext, ber.TypePrimitive, 7, string(token), "serverSaslCreds"))
		if result == ldap.LDAPResultSuccess && alter == "deep-controls" {
			controls := ber.Encode(ber.ClassContext, ber.TypeConstructed, 0, nil, "")
			for depth := 0; depth < 16; depth++ {
				parent := ber.Encode(ber.ClassContext, ber.TypeConstructed, 0, nil, "")
				parent.AppendChild(controls)
				controls = parent
			}
			out.AppendChild(controls)
		}
		if result == ldap.LDAPResultSuccess && alter == "extension" {
			controls := ber.Encode(ber.ClassContext, ber.TypeConstructed, 0, nil, "")
			control := ber.NewSequence("Control")
			control.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "1.2.3.4", "controlType"))
			controls.AppendChild(control)
			out.AppendChild(controls)
		}
		wire := out.Bytes()
		if result == ldap.LDAPResultSuccess && alter == "indefinite" {
			wire = append([]byte{0x30, 0x80}, out.Data.Bytes()...)
			wire = append(wire, 0, 0)
		}
		_, err := conn.Write(wire)
		return err
	}
	if err := reply(id, ldap.LDAPResultSaslBindInProgress, challenge, nil); err != nil {
		return err
	}
	if alter == "decline" {
		return expectNTLMSASLFixtureClose(conn)
	}
	secondID, auth, err := readNTLMSASLFixtureBind(conn)
	if err != nil {
		return err
	}
	if secondID == id {
		return fmt.Errorf("bind legs reused message ID %d", id)
	}
	if err := acceptor.AcceptAuthenticateToken(auth); err != nil {
		return err
	}
	if err := acceptor.Verify(); err != nil {
		return err
	}
	completion, err := acceptor.CompletionToken()
	if err != nil {
		return err
	}
	if alter == "mic" {
		completion[len(completion)-1] ^= 1
	}
	if alter == "no-mic" {
		completion, err = spnego.CreateNegTokenResp(spnego.NegStateAcceptCompleted, nil, nil)
		if err != nil {
			return err
		}
	}
	malformedState := map[string][]byte{
		"padded-state":        {0xa0, 4, 0x0a, 2, 0, 2},
		"missing-state":       {},
		"duplicate-state":     {0xa0, 3, 0x0a, 1, 2, 0xa0, 3, 0x0a, 1, 0},
		"trailing-state-data": {0xa0, 5, 0x0a, 1, 0, 0x05, 0},
	}
	badState, alterState := malformedState[alter]
	if alterState || alter == "extension" {
		completion, err = editNTLMSASLFixtureCompletion(completion, badState, alter == "extension")
		if err != nil {
			return err
		}
	}
	var rawCode []byte
	if alter == "result" {
		rawCode = []byte{0, 0}
	}
	if err := reply(secondID, ldap.LDAPResultSuccess, completion, rawCode); err != nil {
		return err
	}
	if alter == "mic" || alter == "no-mic" || alter == "result" || alterState ||
		alter == "indefinite" || alter == "deep-controls" {
		return expectNTLMSASLFixtureClose(conn)
	}
	protector, err := security.NewAcceptorContext(acceptor.GetSessionKey(), acceptor.Authenticate.NegotiateFlags)
	if err != nil {
		return err
	}
	init, err := spnego.ParseNegTokenInit(offer)
	if err != nil {
		return err
	}
	mechList, err := spnego.MarshalMechTypeList(init.MechTypes)
	if err != nil {
		return err
	}
	var blob spnego.SecurityBlob
	if _, err := blob.Unmarshal(auth); err != nil {
		return err
	}
	var proof spnego.NegTokenResp
	if _, err := proof.Unmarshal(blob.Data); err != nil {
		return err
	}
	if err := protector.VerifySignature(mechList, [security.SignatureSize]byte(proof.MechListMIC)); err != nil {
		return err
	}
	protector.Sign(mechList)
	var size uint32
	if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
		return err
	}
	if size < security.SignatureSize || size > 4096 {
		return fmt.Errorf("invalid wrapped request size %d", size)
	}
	frame := make([]byte, size)
	if _, err := io.ReadFull(conn, frame); err != nil {
		return err
	}
	payload := frame[security.SignatureSize:]
	if bytes.Contains(payload, []byte("defaultNamingContext")) {
		return fmt.Errorf("wrapped LDAP request contains plaintext search attribute")
	}
	protector.DecryptInbound(payload)
	if err := protector.VerifySignature(payload, [security.SignatureSize]byte(frame)); err != nil {
		return err
	}
	search, err := ber.ReadPacket(bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if len(search.Children) < 2 || search.Children[1].Tag != ldap.ApplicationSearchRequest ||
		!bytes.Contains(payload, []byte("defaultNamingContext")) {
		return fmt.Errorf("expected LDAP SearchRequest inside the verified frame")
	}
	response := startTLSFixtureResult(search.Children[0].Value.(int64), ldap.ApplicationSearchResultDone, ldap.LDAPResultSuccess, nil).Bytes()
	response, sig := protector.SealWith(response, response)
	if alter == "tamper" {
		response[len(response)-1] ^= 1
	}
	wire := binary.BigEndian.AppendUint32(nil, uint32(len(sig)+len(response)))
	wire = append(wire, sig[:]...)
	wire = append(wire, response...)
	if alter == "empty-frame" {
		wire = append(make([]byte, 4), wire...)
	}
	if _, err := conn.Write(wire); err != nil {
		return err
	}
	if alter == "tamper" || alter == "empty-frame" {
		return expectNTLMSASLFixtureClose(conn)
	}
	return nil
}

func editNTLMSASLFixtureCompletion(token, state []byte, extension bool) ([]byte, error) {
	var blob spnego.SecurityBlob
	if _, err := blob.Unmarshal(token); err != nil {
		return nil, err
	}
	var sequence, oldState asn1.RawValue
	if _, err := asn1.Unmarshal(blob.Data, &sequence); err != nil {
		return nil, err
	}
	rest, err := asn1.Unmarshal(sequence.Bytes, &oldState)
	if err != nil {
		return nil, err
	}
	sequence.FullBytes = nil
	if extension {
		sequence.Bytes = append(sequence.Bytes, 0xa4, 3, 0x04, 1, 0)
	} else {
		sequence.Bytes = append(state, rest...)
	}
	blob.Data, err = asn1.Marshal(sequence)
	if err != nil {
		return nil, err
	}
	return blob.Marshal()
}

func readNTLMSASLFixtureBind(conn net.Conn) (int64, []byte, error) {
	packet, err := ber.ReadPacket(conn)
	if err != nil {
		return 0, nil, err
	}
	if len(packet.Children) < 2 || packet.Children[1].Tag != ldap.ApplicationBindRequest ||
		len(packet.Children[1].Children) != 3 {
		return 0, nil, fmt.Errorf("expected LDAPv3 BindRequest")
	}
	bind := packet.Children[1].Children
	auth := bind[2]
	if bind[0].Value != int64(3) || bind[1].Value != "" || auth.ClassType != ber.ClassContext ||
		auth.Tag != 3 || len(auth.Children) != 2 || auth.Children[0].Value != "GSS-SPNEGO" ||
		auth.Children[1].Tag != ber.TagOctetString {
		return 0, nil, fmt.Errorf("expected a GSS-SPNEGO SASL bind")
	}
	return packet.Children[0].Value.(int64), auth.Children[1].ByteValue, nil
}

func expectNTLMSASLFixtureClose(conn net.Conn) error {
	var next [1]byte
	n, err := conn.Read(next[:])
	netErr, networkError := err.(net.Error)
	// A TCP peer may reset instead of sending EOF when it closes with unread data.
	if n != 0 || err == nil || (networkError && netErr.Timeout()) {
		return fmt.Errorf("expected connection close without more LDAP traffic, got %d byte(s), %v", n, err)
	}
	return nil
}
