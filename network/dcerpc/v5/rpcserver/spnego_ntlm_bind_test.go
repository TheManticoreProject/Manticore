package rpcserver

import (
	"bytes"
	"encoding/asn1"
	"encoding/binary"
	"reflect"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

func TestSPNEGONTLMAuthenticatedBind(t *testing.T) {
	for _, tc := range []struct {
		name          string
		password      string
		level         uint8
		fallback      bool
		noFlags       flags.NegotiateFlags
		mutate        func(*pdu.SecTrailer, *spnego.NegTokenResp)
		malform       func([]byte)
		emptyContexts bool
		auth3         bool
		wantFault     bool
	}{
		{name: "verified credentials", password: "Passw0rd!"},
		{name: "integrity after mechanism list MIC", password: "Passw0rd!", level: pdu.AuthLevelPktIntegrity},
		{name: "privacy after mechanism list MIC", password: "Passw0rd!", level: pdu.AuthLevelPktPrivacy},
		{name: "fallback with mechanism list MIC", password: "Passw0rd!", fallback: true},
		{name: "fallback without mechanism list MIC", password: "Passw0rd!", fallback: true, wantFault: true,
			mutate: func(_ *pdu.SecTrailer, token *spnego.NegTokenResp) { token.MechListMIC = nil }},
		{name: "integrity without signing", password: "Passw0rd!", level: pdu.AuthLevelPktIntegrity,
			noFlags: flags.NTLMSSP_NEGOTIATE_SIGN, wantFault: true},
		{name: "privacy without sealing", password: "Passw0rd!", level: pdu.AuthLevelPktPrivacy,
			noFlags: flags.NTLMSSP_NEGOTIATE_SEAL, wantFault: true},
		{name: "privacy without 128 bit keys", password: "Passw0rd!", level: pdu.AuthLevelPktPrivacy,
			noFlags: flags.NTLMSSP_NEGOTIATE_128, wantFault: true},
		{name: "wrong password", password: "wrong", wantFault: true},
		{name: "wrong context ID", password: "Passw0rd!", wantFault: true,
			mutate: func(trailer *pdu.SecTrailer, _ *spnego.NegTokenResp) { trailer.AuthContextID++ }},
		{name: "wrong level", password: "Passw0rd!", wantFault: true,
			mutate: func(trailer *pdu.SecTrailer, _ *spnego.NegTokenResp) { trailer.AuthLevel = pdu.AuthLevelPktIntegrity }},
		{name: "changed mechanism", password: "Passw0rd!", wantFault: true,
			mutate: func(_ *pdu.SecTrailer, token *spnego.NegTokenResp) { token.SupportedMech = spnego.KerberosOID }},
		{name: "tampered mechanism list MIC", password: "Passw0rd!", wantFault: true,
			mutate: func(_ *pdu.SecTrailer, token *spnego.NegTokenResp) { token.MechListMIC[0] ^= 1 }},
		{name: "empty presentation context list", password: "Passw0rd!", emptyContexts: true, wantFault: true},
		{name: "verifier padding overlaps presentation context", password: "Passw0rd!", wantFault: true,
			malform: func(frame []byte) {
				trailer := len(frame) - int(binary.LittleEndian.Uint16(frame[10:12])) - pdu.SecTrailerSize
				frame[trailer+2] += 4
			}},
		{name: "truncated continuation fragment", password: "Passw0rd!", wantFault: true,
			malform: func(frame []byte) {
				trailer := len(frame) - int(binary.LittleEndian.Uint16(frame[10:12])) - pdu.SecTrailerSize
				// Keep the advertised context boundary consistent so only the
				// actual fragment extent check can reject the missing bytes.
				frame[trailer+2] += 4
				binary.LittleEndian.PutUint16(frame[8:10], uint16(len(frame)+4))
			}},
		{name: "SPNEGO is not completed by AUTH3", password: "Passw0rd!", auth3: true, wantFault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stubService{answer: []byte("verified reply")}
			dispatcher := ntlmEndpoint(t, service)
			// Test the signed token exchange on main too, where the endpoint
			// does not offer a configuration switch for SPNEGO.
			if field := reflect.ValueOf(dispatcher.ntlm).Elem().FieldByName("AllowSPNEGONTLM"); field.IsValid() {
				field.SetBool(true)
			}
			dispatcher.OnAcceptContext(func(*spnego.AcceptContext) {
				t.Fatal("configured SPNEGO invoked the raw NTLM acceptor hook")
			})
			association := dispatcher.Open()
			defer association.Close()

			level := tc.level
			if level == 0 {
				level = pdu.AuthLevelConnect
			}
			initiator := spnego.NewAuthContext(spnego.AuthTypeNTLM, "LAB", "alice", tc.password, "CLIENT", true)
			negotiateFlags := flags.NTLMSSP_NEGOTIATE_UNICODE | flags.NTLMSSP_NEGOTIATE_NTLM |
				flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY | flags.NTLMSSP_NEGOTIATE_128 |
				flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_KEY_EXCH
			if level == pdu.AuthLevelPktPrivacy {
				negotiateFlags |= flags.NTLMSSP_NEGOTIATE_SEAL
			}
			offer, err := initiator.CreateNegotiateToken(negotiateFlags&^tc.noFlags, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.fallback {
				init, err := spnego.ParseNegTokenInit(offer)
				if err != nil {
					t.Fatal(err)
				}
				init.MechTypes = []asn1.ObjectIdentifier{spnego.KerberosOID, spnego.NtlmOID}
				init.MechToken = nil
				initiator.MechListDER, err = spnego.MarshalMechTypeList(init.MechTypes)
				if err != nil {
					t.Fatal(err)
				}
				offer, err = init.Marshal()
				if err != nil {
					t.Fatal(err)
				}
			}
			var bind pdu.Bind
			if _, err := bind.Unmarshal(bindRequest(t, 7, 4280, testSyntax())); err != nil {
				t.Fatal(err)
			}
			bind.SecTrailer = pdu.SecTrailer{AuthType: pdu.AuthTypeGSSNegotiate, AuthLevel: level, AuthContextID: 73}
			if level >= pdu.AuthLevelPktIntegrity {
				bind.Header.PacketFlags |= pdu.PFCSupportHeaderSign
			}
			bind.AuthValue = offer
			first, err := bind.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			challenge, err := association.Handle(first)
			if err != nil {
				t.Fatal(err)
			}
			header, err := pdu.PeekHeader(challenge)
			if err != nil {
				t.Fatal(err)
			}
			if header.PacketType != pdu.PacketTypeBindAck {
				t.Fatalf("SPNEGO bind returned %s, want bind_ack", header.PacketType)
			}
			trailer, challengeToken, err := pdu.ExtractAuthVerifier(challenge)
			if err != nil || trailer == nil || trailer.AuthType != bind.SecTrailer.AuthType ||
				trailer.AuthLevel != bind.SecTrailer.AuthLevel || trailer.AuthContextID != bind.SecTrailer.AuthContextID {
				t.Fatalf("bind_ack has an unexpected SPNEGO verifier: %+v, %v", trailer, err)
			}
			premature, err := association.Handle(callRequest(t, 8, 0, nil))
			if err != nil || len(premature) < pdu.HeaderSize || pdu.PacketType(premature[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
				t.Fatalf("call before local credential verification reached the service: %v", err)
			}
			if tc.fallback {
				challengeToken = spnegoNTLMFallbackChallenge(t, association, bind, challengeToken, initiator.NegotiateMessageBytes)
			}
			auth, err := initiator.CreateAuthenticateTokenFromChallengeToken(challengeToken)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				var wrapper spnego.SecurityBlob
				if _, err := wrapper.Unmarshal(auth); err != nil {
					t.Fatal(err)
				}
				var response spnego.NegTokenResp
				if _, err := response.Unmarshal(wrapper.Data); err != nil {
					t.Fatal(err)
				}
				tc.mutate(&bind.SecTrailer, &response)
				wrapper.Data, err = response.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				auth, err = wrapper.Marshal()
				if err != nil {
					t.Fatal(err)
				}
			}
			bind.Header.CallID = 9
			bind.AuthValue = auth
			continuation, err := bind.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			continuation[2] = byte(pdu.PacketTypeAlterContext)
			if tc.emptyContexts {
				continuation[pdu.HeaderSize+8] = 0 // n_context_elem
			}
			if tc.malform != nil {
				tc.malform(continuation)
			}
			if tc.auth3 {
				third := &pdu.Auth3{Header: pdu.NewHeader(pdu.PacketTypeAuth3, pdu.PFCFirstFrag|pdu.PFCLastFrag, 9),
					SecTrailer: bind.SecTrailer, AuthValue: auth}
				continuation, err = third.Marshal()
				if err != nil {
					t.Fatal(err)
				}
			}
			done, err := association.Handle(continuation)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.auth3:
				if len(done) != 0 {
					t.Fatal("AUTH3 unexpectedly returned a reply")
				}
			case tc.wantFault:
				want := uint32(pdu.NCASFaultAccessDenied)
				if tc.emptyContexts {
					want = pdu.NCASProtoError
				}
				var fault pdu.Fault
				if _, err := fault.Unmarshal(done); err != nil || fault.Status != want {
					t.Fatalf("invalid SPNEGO continuation returned status %#x, want %#x: %v", fault.Status, want, err)
				}
			default:
				if len(done) < pdu.HeaderSize || pdu.PacketType(done[2]) != pdu.PacketTypeAlterContextResp {
					t.Fatalf("SPNEGO did not return alter_context_resp: packet %x", done)
				}
				_, token, err := pdu.ExtractAuthVerifier(done)
				if err != nil {
					t.Fatal(err)
				}
				if err := initiator.VerifyServerMechListMIC(token); err != nil {
					t.Fatal(err)
				}
			}
			stub := []byte("hello")
			request := callRequest(t, 10, 0, stub)
			var sec *security.Context
			if !tc.wantFault && level >= pdu.AuthLevelPktIntegrity {
				sec, err = security.NewContextAfterMechListMIC(initiator.GetSessionKey(), initiator.NTLMFlags())
				if err != nil {
					t.Fatal(err)
				}
				request = spnegoNTLMProtectedRequest(t, stub, bind.SecTrailer, sec)
			}
			reply, err := association.Handle(request)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantFault {
				if len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
					t.Fatal("rejected SPNEGO continued to dispatch requests")
				}
				return
			}
			var responseStub []byte
			if sec != nil {
				responseStub = verifySPNEGONTLMProtectedResponse(t, reply, bind.SecTrailer, sec)
			} else {
				var response pdu.Response
				if _, err := response.Unmarshal(reply); err != nil {
					t.Fatal(err)
				}
				responseStub = response.Stub
			}
			if !bytes.Equal(responseStub, service.answer) || service.callCount() != 1 || !bytes.Equal(service.lastStub, stub) {
				t.Fatal("authenticated RPC did not dispatch the call with the original stub")
			}
		})
	}
}

func TestSPNEGONTLMRequiresLocalOptIn(t *testing.T) {
	initiator := spnego.NewAuthContext(spnego.AuthTypeNTLM, "LAB", "alice", "Passw0rd!", "CLIENT", true)
	offer, err := initiator.CreateNegotiateToken(flags.NTLMSSP_NEGOTIATE_UNICODE|flags.NTLMSSP_NEGOTIATE_NTLM, nil)
	if err != nil {
		t.Fatal(err)
	}
	var bind pdu.Bind
	if _, err := bind.Unmarshal(bindRequest(t, 7, 4280, testSyntax())); err != nil {
		t.Fatal(err)
	}
	bind.SecTrailer = pdu.SecTrailer{AuthType: pdu.AuthTypeGSSNegotiate, AuthLevel: pdu.AuthLevelConnect, AuthContextID: 73}
	kerberosOnly, err := (&spnego.NegTokenInit{MechTypes: []asn1.ObjectIdentifier{spnego.KerberosOID}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		optIn       bool
		localLookup bool
		token       []byte
	}{
		{name: "default raw NTLM", localLookup: true, token: offer},
		{name: "opt in without local verifier", optIn: true, token: offer},
		{name: "no supported mechanism", optIn: true, localLookup: true, token: kerberosOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatcher := ntlmEndpoint(t, &stubService{})
			if field := reflect.ValueOf(dispatcher.ntlm).Elem().FieldByName("AllowSPNEGONTLM"); field.IsValid() {
				field.SetBool(tc.optIn)
			}
			if !tc.localLookup {
				dispatcher.ntlm.CredentialLookup = nil
			}
			association := dispatcher.Open()
			defer association.Close()
			bind.AuthValue = tc.token
			wire, err := bind.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			reply, err := association.Handle(wire)
			if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeBindNak {
				t.Fatalf("endpoint offered SPNEGO without configuration and a local verifier: %v", err)
			}
		})
	}
}

func spnegoNTLMFallbackChallenge(t *testing.T, association *Association, bind pdu.Bind, selection, negotiate []byte) []byte {
	t.Helper()
	var wrapper spnego.SecurityBlob
	if _, err := wrapper.Unmarshal(selection); err != nil {
		t.Fatal(err)
	}
	var response spnego.NegTokenResp
	if _, err := response.Unmarshal(wrapper.Data); err != nil || response.NegState != spnego.NegStateRequestMIC ||
		!response.SupportedMech.Equal(spnego.NtlmOID) || len(response.ResponseToken) != 0 {
		t.Fatalf("NTLM fallback did not request a mechanism list MIC: %+v, %v", response, err)
	}
	next := &spnego.NegTokenResp{SuppressNegState: true, ResponseToken: negotiate}
	data, err := next.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	bind.AuthValue, err = (&spnego.SecurityBlob{Data: data}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	bind.Header.CallID = 8
	wire, err := bind.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	wire[2] = byte(pdu.PacketTypeAlterContext)
	reply, err := association.Handle(wire)
	if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeAlterContextResp {
		t.Fatalf("NTLM fallback did not return a continuation: %v", err)
	}
	_, token, err := pdu.ExtractAuthVerifier(reply)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapper.Unmarshal(token); err != nil {
		t.Fatal(err)
	}
	response = spnego.NegTokenResp{}
	if _, err := response.Unmarshal(wrapper.Data); err != nil || len(response.SupportedMech) != 0 || len(response.ResponseToken) == 0 {
		t.Fatalf("NTLM fallback did not return only the challenge: %v", err)
	}
	// AuthContext needs the already selected mechanism to parse the challenge.
	response.SupportedMech = spnego.NtlmOID
	wrapper.Data, err = response.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	token, err = wrapper.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func spnegoNTLMProtectedRequest(t *testing.T, stub []byte, trailer pdu.SecTrailer, sec *security.Context) []byte {
	t.Helper()
	padded := make([]byte, 16)
	copy(padded, stub)
	request := callRequest(t, 10, 0, padded)
	binary.LittleEndian.PutUint32(request[pdu.HeaderSize:], uint32(len(stub)))
	binary.LittleEndian.PutUint16(request[8:10], uint16(len(request)+pdu.SecTrailerSize+security.SignatureSize))
	binary.LittleEndian.PutUint16(request[10:12], security.SignatureSize)
	trailer.AuthPadLength = uint8(len(padded) - len(stub))
	request = append(request, trailer.Marshal()...)
	var signature [security.SignatureSize]byte
	if trailer.AuthLevel == pdu.AuthLevelPktPrivacy {
		start := pdu.HeaderSize + 8
		onWire, sig := sec.SealWith(request, request[start:start+len(padded)])
		copy(request[start:], onWire)
		signature = sig
	} else {
		signature = sec.Sign(request)
	}
	return append(request, signature[:]...)
}

func verifySPNEGONTLMProtectedResponse(t *testing.T, reply []byte, want pdu.SecTrailer, sec *security.Context) []byte {
	t.Helper()
	trailer, token, err := pdu.ExtractAuthVerifier(reply)
	if err != nil || trailer == nil || trailer.AuthType != want.AuthType || trailer.AuthContextID != want.AuthContextID ||
		trailer.AuthLevel != want.AuthLevel || len(token) != security.SignatureSize || pdu.PacketType(reply[2]) != pdu.PacketTypeResponse {
		t.Fatalf("SPNEGO call did not return a protected response: %v", err)
	}
	signed := reply[:len(reply)-len(token)]
	if want.AuthLevel == pdu.AuthLevelPktPrivacy {
		sec.DecryptInbound(signed[pdu.HeaderSize+8 : len(signed)-pdu.SecTrailerSize])
	}
	var signature [security.SignatureSize]byte
	copy(signature[:], token)
	if err := sec.VerifySignature(signed, signature); err != nil {
		t.Fatal(err)
	}
	return signed[pdu.HeaderSize+8 : len(signed)-pdu.SecTrailerSize-int(trailer.AuthPadLength)]
}
