package rpcserver

import (
	"bytes"
	"encoding/asn1"
	"encoding/binary"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

func TestSPNEGOKerberosPacketIntegrity(t *testing.T) {
	t.Run("verification trailer aligned to final request fragment", func(t *testing.T) {
		service := &stubService{answer: []byte("verified reply")}
		association, initiator, trailer := establishSPNEGOKerberosIntegrity(t, service, kerberosIntegrityBind{})
		first := integrityKerberosRequestFragment(t, initiator, trailer, []byte("a"), pdu.PFCFirstFrag)
		reply, err := association.Handle(first)
		if err != nil || len(reply) != 0 || service.callCount() != 0 {
			t.Fatalf("first fragment was not held for reassembly: %v", err)
		}
		finalStub := appendTestRPCPresentationVerification(t, []byte("bcde"), "")
		final := integrityKerberosRequestFragment(t, initiator, trailer, finalStub, pdu.PFCLastFrag)
		reply, err = association.Handle(final)
		if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeResponse ||
			service.callCount() != 1 || !bytes.Equal(service.lastStub, []byte("abcde")) {
			t.Fatalf("the final fragment's aligned verification trailer rejected valid data: %v", err)
		}
	})
	for _, tc := range []struct {
		name         string
		bind         kerberosIntegrityBind
		mutate       func([]byte)
		trailer      func(*pdu.SecTrailer)
		verification string
		validTrailer bool
		remap        bool
	}{
		{name: "verified fragmented reply and rejected replay"},
		{name: "native bare AP token with mechanism list MIC", bind: kerberosIntegrityBind{bare: true, mic: true}},
		{name: "tampered mechanism list MIC", bind: kerberosIntegrityBind{mic: true, badMIC: true}},
		{name: "wrong DCE third-leg nonce", bind: kerberosIntegrityBind{badNonce: true}},
		{name: "wrong DCE third-leg context ID", bind: kerberosIntegrityBind{wrongContext: true}},
		{name: "privacy bind requires confidentiality", bind: kerberosIntegrityBind{level: pdu.AuthLevelPktPrivacy, rejectBind: true}},
		{name: "header signing required", bind: kerberosIntegrityBind{noHeaderSign: true}},
		{name: "DCE capability required", bind: kerberosIntegrityBind{omitFlags: gssapi.GSSDCEStyleFlag}},
		{name: "integrity capability required", bind: kerberosIntegrityBind{omitFlags: gssapi.GSSIntegFlag}},
		{name: "cannot rebind an integrity context at CONNECT", bind: kerberosIntegrityBind{rebindConnect: true}},
		{name: "cannot remap a protected context to a different interface", remap: true},
		{name: "first signed call requires presentation verification", verification: "missing"},
		{name: "signed presentation verification binds the interface", verification: "wrong interface"},
		{name: "signed presentation verification binds the transfer syntax", verification: "wrong transfer"},
		{name: "signed first call requires the presentation command", verification: "no presentation command"},
		{name: "signed verification trailer requires a valid command length", verification: "bad length"},
		{name: "signed presentation command requires the exact length", verification: "long presentation"},
		{name: "signed verification trailer requires a final command", verification: "no final command"},
		{name: "signed verification trailer ends after its last command", verification: "trailing trailer bytes"},
		{name: "signed verification trailer rejects duplicate commands", verification: "duplicate command"},
		{name: "signed header verification binds the opnum", verification: "wrong header"},
		{name: "additional well-formed verification commands", verification: "extra commands", validTrailer: true},
		{name: "unsupported required verification command", verification: "unknown command"},
		{name: "tampered stub", mutate: func(frame []byte) { frame[pdu.HeaderSize+8] ^= 1 }},
		{name: "tampered opnum", mutate: func(frame []byte) { frame[pdu.HeaderSize+6] ^= 1 }},
		{name: "tampered security context", mutate: func(frame []byte) {
			offset := len(frame) - int(binary.LittleEndian.Uint16(frame[10:12])) - pdu.SecTrailerSize
			frame[offset+4] ^= 1
		}},
		{name: "signed request lists the wrong security context", trailer: func(trailer *pdu.SecTrailer) { trailer.AuthContextID++ }},
		{name: "signed request lists the wrong protection level", trailer: func(trailer *pdu.SecTrailer) { trailer.AuthLevel = pdu.AuthLevelConnect }},
		{name: "signed request lists the wrong provider", trailer: func(trailer *pdu.SecTrailer) { trailer.AuthType = pdu.AuthTypeNTLMSSP }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stubService{answer: bytes.Repeat([]byte("kerberos RPC reply "), 55)}
			association, initiator, trailer := establishSPNEGOKerberosIntegrity(t, service, tc.bind)
			if association == nil {
				if service.callCount() != 0 {
					t.Fatal("Kerberos dispatched a call after rejecting the bind")
				}
				return
			}
			if tc.remap {
				change := bindRequest(t, 11, 504, otherSyntax())
				change[2] = byte(pdu.PacketTypeAlterContext)
				raw, err := association.Handle(change)
				if err != nil || len(raw) < pdu.HeaderSize || pdu.PacketType(raw[2]) != pdu.PacketTypeAlterContextResp {
					t.Fatalf("changed presentation context was not answered: %v", err)
				}
				raw[2] = byte(pdu.PacketTypeBindAck)
				var response pdu.BindAck
				if _, err := response.Unmarshal(raw); err != nil || len(response.Results) != 1 || response.Results[0].Result == pdu.ResultAcceptance {
					t.Fatalf("protected context ID was remapped to another service: %v", err)
				}
			}

			first, err := association.Handle(callRequest(t, 11, 0, nil))
			if err != nil || len(first) < pdu.HeaderSize || pdu.PacketType(first[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
				t.Fatalf("Kerberos accepted a request without a packet verifier: %v", err)
			}
			stub := []byte("protected argument!!")
			if tc.trailer != nil {
				tc.trailer(&trailer)
			}
			body := appendTestRPCPresentationVerification(t, stub, tc.verification)
			request := integrityKerberosRequest(t, initiator, trailer, body)
			if tc.mutate != nil {
				tc.mutate(request)
			}
			reply, err := association.Handle(request)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil || tc.trailer != nil || (tc.verification != "" && !tc.validTrailer) {
				if len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
					t.Fatal("Kerberos packet-integrity context dispatched a tampered request")
				}
				return
			}

			var returned []byte
			fragments := splitPDUs(t, reply)
			if len(fragments) < 2 {
				t.Fatal("expected a signed multi-fragment reply")
			}
			for _, fragment := range fragments {
				var response pdu.Response
				if _, err := response.Unmarshal(fragment); err != nil {
					t.Fatal(err)
				}
				if len(fragment) > 504 {
					t.Fatalf("Kerberos response fragment exceeded the negotiated size: %d", len(fragment))
				}
				verifier, mic, err := pdu.ExtractAuthVerifier(fragment)
				if err != nil || verifier == nil || verifier.AuthType != trailer.AuthType ||
					verifier.AuthLevel != trailer.AuthLevel || verifier.AuthContextID != trailer.AuthContextID {
					t.Fatalf("Kerberos response lacked the bound verifier: %v", err)
				}
				if err := initiator.VerifyMIC(fragment[:len(fragment)-len(mic)], mic); err != nil {
					t.Fatalf("Kerberos response did not sign the entire fragment: %v", err)
				}
				returned = append(returned, response.Stub[:len(response.Stub)-int(verifier.AuthPadLength)]...)
			}
			if !bytes.Equal(returned, service.answer) || !bytes.Equal(service.lastStub, stub) || service.callCount() != 1 {
				t.Fatal("Kerberos data did not survive RPC fragmentation")
			}
			replay, err := association.Handle(request)
			if err != nil || len(replay) < pdu.HeaderSize || pdu.PacketType(replay[2]) != pdu.PacketTypeFault || service.callCount() != 1 {
				t.Fatalf("Kerberos packet-integrity context dispatched a replayed request: %v", err)
			}
			// A later application stub may itself contain the signature
			// bytes. An incomplete trailer candidate remains application data.
			later := append(bytes.Clone(stub), 0x8a, 0xe3, 0x13, 0x71, 0x02, 0xf4, 0x36, 0x71, 0, 0, 0, 0)
			second, err := association.Handle(integrityKerberosRequest(t, initiator, trailer, later))
			if err != nil || len(second) < pdu.HeaderSize || pdu.PacketType(second[2]) != pdu.PacketTypeResponse ||
				service.callCount() != 2 || !bytes.Equal(service.lastStub, later) {
				t.Fatalf("a verified presentation was not retained for a second call: %v", err)
			}
			if _, err := initiator.MakeMIC(nil); err != nil {
				t.Fatal(err)
			}
			gap, err := association.Handle(integrityKerberosRequest(t, initiator, trailer, stub))
			if err != nil || len(gap) < pdu.HeaderSize || pdu.PacketType(gap[2]) != pdu.PacketTypeFault || service.callCount() != 2 {
				t.Fatalf("Kerberos packet-integrity context dispatched a request with a sequence gap: %v", err)
			}
		})
	}
}

func appendTestRPCPresentationVerification(t *testing.T, stub []byte, variant string) []byte {
	t.Helper()
	if variant == "missing" {
		return stub
	}
	interfaceID, transferID := testSyntax(), syntax.NDRTransferSyntax()
	switch variant {
	case "wrong interface":
		interfaceID = otherSyntax()
	case "wrong transfer":
		transferID = otherSyntax()
	}
	body := append(bytes.Clone(stub), 0x8a, 0xe3, 0x13, 0x71, 0x02, 0xf4, 0x36, 0x71)
	switch variant {
	case "unknown command":
		body = append(body, 0x42, 0x80, 0, 0)
	case "no presentation command":
		return append(body, 1, 0x40, 4, 0, 1, 0, 0, 0)
	case "duplicate command":
		body = append(body, 1, 0, 4, 0, 1, 0, 0, 0, 1, 0, 4, 0, 1, 0, 0, 0)
	case "extra commands", "wrong header":
		body = append(body, 1, 0, 4, 0, 1, 0, 0, 0x80)
		opnum := byte(0)
		if variant == "wrong header" {
			opnum = 1
		}
		body = append(body, 3, 0, 16, 0, 0, 0, 0, 0, 0x10, 0, 0, 0, 12, 0, 0, 0, 0, 0, opnum, 0)
	}
	final, size := byte(0x40), byte(40)
	switch variant {
	case "bad length":
		size--
	case "long presentation":
		size += 4
	case "no final command":
		final = 0
	}
	body = append(body, 2, final, size, 0)
	for _, id := range []syntax.SyntaxID{interfaceID, transferID} {
		wire, err := id.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		body = append(body, wire...)
	}
	if variant == "trailing trailer bytes" || variant == "long presentation" {
		body = append(body, 0, 0, 0, 0)
	}
	return body
}

type kerberosIntegrityBind struct {
	bare          bool
	mic           bool
	badMIC        bool
	badNonce      bool
	wrongContext  bool
	noHeaderSign  bool
	omitFlags     uint32
	extraFlags    uint32
	level         uint8
	rejectBind    bool
	rebindConnect bool
}

func establishSPNEGOKerberosIntegrity(t *testing.T, service Service, options kerberosIntegrityBind) (*Association, *gssapi.SecContext, pdu.SecTrailer) {
	t.Helper()
	const realm = "EXAMPLE.INVALID"
	const etype = messages.ETypeAES128CTSHMACSHA196
	serverName := messages.PrincipalName{NameType: messages.NameTypeSRVInst, NameString: []string{"host", "rpc.example.invalid"}}
	clientName := messages.PrincipalName{NameType: messages.NameTypePrincipal, NameString: []string{"alice"}}
	serviceKey := bytes.Repeat([]byte{0x42}, 16)
	sessionKey := bytes.Repeat([]byte{0x67}, 16)
	ticket := testKerberosServiceTicket(t, time.Now(), serverName, clientName, realm, serviceKey, sessionKey)

	dispatcher := New(service, &secondService{answer: []byte("different service ran")})
	dispatcher.EnableKerberos(gssapi.AcceptOptions{ServiceName: serverName, ServiceRealm: realm,
		Keys: []gssapi.ServiceKey{{EType: etype, Key: serviceKey}}, ReplayCache: gssapi.NewReplayCache()})
	association := dispatcher.Open()
	t.Cleanup(func() { _ = association.Close() })

	initOptions := gssapi.InitOptions{
		TicketRaw: ticket, SessionKey: sessionKey, SessionEType: etype, ClientName: clientName, ClientRealm: realm,
		Flags:  gssapi.GSSDCEStyleFlag | gssapi.GSSIntegFlag | gssapi.GSSSequenceFlag | gssapi.GSSReplayFlag,
		Mutual: true, ZeroSeqNumber: true,
	}
	initOptions.Flags &^= options.omitFlags
	initOptions.Flags |= options.extraFlags
	apReq, initiator, err := gssapi.InitSecContext(initOptions)
	if err != nil {
		t.Fatal(err)
	}
	if options.bare {
		if _, apReq, err = gssapi.UnwrapToken(apReq); err != nil {
			t.Fatal(err)
		}
	}
	mechanisms := []asn1.ObjectIdentifier{spnego.MSKerberosOID, spnego.KerberosOID}
	offer, err := (&spnego.NegTokenInit{
		MechTypes: mechanisms,
		MechToken: apReq,
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var bind pdu.Bind
	if _, err := bind.Unmarshal(bindRequest(t, 8, 504, testSyntax())); err != nil {
		t.Fatal(err)
	}
	if !options.noHeaderSign {
		bind.Header.PacketFlags |= pdu.PFCSupportHeaderSign
	}
	bind.AuthValue = offer
	bind.SecTrailer = pdu.SecTrailer{AuthType: pdu.AuthTypeGSSNegotiate, AuthLevel: pdu.AuthLevelPktIntegrity, AuthContextID: 73}
	if options.level != 0 {
		bind.SecTrailer.AuthLevel = options.level
	}
	first, err := bind.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ack, err := association.Handle(first)
	if err != nil {
		t.Fatal(err)
	}
	header, err := pdu.PeekHeader(ack)
	if err != nil {
		t.Fatal(err)
	}
	if options.noHeaderSign || options.omitFlags != 0 || options.rejectBind {
		if header.PacketType != pdu.PacketTypeBindNak {
			t.Fatalf("Kerberos accepted integrity without required capabilities: %s", header.PacketType)
		}
		return nil, nil, pdu.SecTrailer{}
	}
	if header.PacketType != pdu.PacketTypeBindAck {
		t.Fatalf("Kerberos SPNEGO level %d returned %s, want bind_ack", bind.SecTrailer.AuthLevel, header.PacketType)
	}
	if !header.PacketFlags.Has(pdu.PFCSupportHeaderSign) {
		t.Fatal("Kerberos integrity did not negotiate header signing")
	}
	security, token, err := pdu.ExtractAuthVerifier(ack)
	if err != nil || security == nil || security.AuthType != bind.SecTrailer.AuthType ||
		security.AuthContextID != bind.SecTrailer.AuthContextID || security.AuthLevel != bind.SecTrailer.AuthLevel {
		t.Fatalf("Kerberos SPNEGO bind ack has the wrong context: %v", err)
	}
	var wrapper spnego.SecurityBlob
	if _, err := wrapper.Unmarshal(token); err != nil {
		t.Fatal(err)
	}
	var accept spnego.NegTokenResp
	if _, err := accept.Unmarshal(wrapper.Data); err != nil || accept.NegState != spnego.NegStateAcceptIncomplete ||
		!accept.SupportedMech.Equal(spnego.MSKerberosOID) {
		t.Fatalf("server did not select the offered Kerberos mechanism: %v", err)
	}
	if err := initiator.AcceptAPRepRaw(accept.ResponseToken); err != nil {
		t.Fatal(err)
	}
	early, err := association.Handle(callRequest(t, 9, 0, nil))
	if err != nil || len(early) < pdu.HeaderSize || pdu.PacketType(early[2]) != pdu.PacketTypeFault {
		t.Fatalf("Kerberos SPNEGO dispatched before its third leg: %v", err)
	}
	beforeThird := *initiator
	verifiedStub := appendTestRPCPresentationVerification(t, nil, "")
	early, err = association.Handle(integrityKerberosRequest(t, &beforeThird, bind.SecTrailer, verifiedStub))
	if err != nil || len(early) < pdu.HeaderSize || pdu.PacketType(early[2]) != pdu.PacketTypeFault {
		t.Fatalf("Kerberos SPNEGO dispatched a signed call before its third leg: %v", err)
	}
	last, err := initiator.MakeAPRep()
	if err != nil {
		t.Fatal(err)
	}
	if options.badNonce {
		last = changeTestKerberosAPRepNonce(t, last, sessionKey)
	}
	completion := &spnego.NegTokenResp{ResponseToken: last, SuppressNegState: true}
	if options.mic {
		list, err := spnego.MarshalMechTypeList(mechanisms)
		if err != nil {
			t.Fatal(err)
		}
		completion.MechListMIC, err = initiator.MakeMIC(list)
		if err != nil {
			t.Fatal(err)
		}
		if options.badMIC {
			completion.MechListMIC[len(completion.MechListMIC)-1] ^= 1
		}
	}
	wrapper.Data, err = completion.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	bind.AuthValue, err = wrapper.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	bind.Header.CallID = 10
	bind.Header.PacketFlags &^= pdu.PFCSupportHeaderSign
	if options.wrongContext {
		bind.SecTrailer.AuthContextID++
	}
	wire, err := bind.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	wire[2] = byte(pdu.PacketTypeAlterContext)
	reply, err := association.Handle(wire)
	if options.badMIC || options.badNonce || options.wrongContext {
		if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault {
			t.Fatalf("Kerberos admitted an invalid third leg: %v", err)
		}
		return nil, nil, pdu.SecTrailer{}
	}
	if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeAlterContextResp {
		t.Fatalf("Kerberos SPNEGO did not complete its third leg: %v", err)
	}
	if options.mic {
		_, token, err := pdu.ExtractAuthVerifier(reply)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wrapper.Unmarshal(token); err != nil {
			t.Fatal(err)
		}
		var done spnego.NegTokenResp
		if _, err := done.Unmarshal(wrapper.Data); err != nil || done.NegState != spnego.NegStateAcceptCompleted {
			t.Fatalf("SPNEGO completion did not accept Kerberos: %v", err)
		}
		list, err := spnego.MarshalMechTypeList(mechanisms)
		if err != nil {
			t.Fatal(err)
		}
		if err := initiator.VerifyMIC(list, done.MechListMIC); err != nil {
			t.Fatalf("server mechanism list MIC did not verify: %v", err)
		}
	}
	if options.rebindConnect {
		initOptions.Flags = 0
		connectToken, _, err := gssapi.InitSecContext(initOptions)
		if err != nil {
			t.Fatal(err)
		}
		rebind := bind
		rebind.AuthValue = connectToken
		rebind.SecTrailer.AuthType = pdu.AuthTypeGSSKerberos
		rebind.SecTrailer.AuthLevel = pdu.AuthLevelConnect
		wire, err := rebind.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		reply, err := association.Handle(wire)
		if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeBindNak {
			t.Fatalf("Kerberos accepted rebinding at a lower protection level: %v", err)
		}
	}
	return association, initiator, bind.SecTrailer
}

func integrityKerberosRequest(t *testing.T, ctx *gssapi.SecContext, trailer pdu.SecTrailer, stub []byte) []byte {
	t.Helper()
	return integrityKerberosRequestFragment(t, ctx, trailer, stub, pdu.PFCFirstFrag|pdu.PFCLastFrag)
}

func integrityKerberosRequestFragment(t *testing.T, ctx *gssapi.SecContext, trailer pdu.SecTrailer, stub []byte, flags pdu.PFCFlags) []byte {
	t.Helper()
	trailer.AuthPadLength = uint8((16 - len(stub)%16) % 16)
	padded := append(bytes.Clone(stub), make([]byte, trailer.AuthPadLength)...)
	frame := callRequest(t, 12, 0, padded)
	frame[3] = byte(flags)
	binary.LittleEndian.PutUint32(frame[pdu.HeaderSize:], uint32(len(stub)))
	tokenLen := ctx.MICTokenLen()
	binary.LittleEndian.PutUint16(frame[8:10], uint16(len(frame)+pdu.SecTrailerSize+tokenLen))
	binary.LittleEndian.PutUint16(frame[10:12], uint16(tokenLen))
	frame = append(frame, trailer.Marshal()...)
	mic, err := ctx.MakeMIC(frame)
	if err != nil {
		t.Fatal(err)
	}
	return append(frame, mic...)
}
