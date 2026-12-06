package rpcserver

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	kerbcrypto "github.com/TheManticoreProject/Manticore/network/kerberos/v5/crypto"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

func TestKerberosConnectAuthenticatedBind(t *testing.T) {
	now := time.Now().UTC()
	serviceName := messages.PrincipalName{NameType: messages.NameTypeSRVInst, NameString: []string{"host", "rpc.example.invalid"}}
	serviceKey := bytes.Repeat([]byte{0x42}, 16)
	sessionKey := bytes.Repeat([]byte{0x67}, 16)
	clientName := messages.PrincipalName{NameType: messages.NameTypePrincipal, NameString: []string{"alice"}}
	const realm = "EXAMPLE.INVALID"

	ticket := testKerberosServiceTicket(t, now, serviceName, clientName, realm, serviceKey, sessionKey)
	for _, tc := range []struct {
		name      string
		mutual    bool
		bare      bool
		dce       bool
		finalLeg  string
		truncated bool
		disabled  bool
		level     uint8
		configure func(*gssapi.AcceptOptions)
		wantAck   bool
	}{
		{name: "verified ticket and mutual reply", mutual: true, wantAck: true},
		{name: "bare Windows ticket and mutual reply", mutual: true, bare: true, wantAck: true},
		{name: "initiator does not request mutual authentication", wantAck: true},
		{name: "DCE style without mutual AP option", bare: true, dce: true, wantAck: true},
		{name: "DCE style rejects reflected server reply", bare: true, dce: true, finalLeg: "reflected", wantAck: true},
		{name: "DCE style rejects wrong nonce", bare: true, dce: true, finalLeg: "wrong nonce", wantAck: true},
		{name: "DCE style rejects wrong context", bare: true, dce: true, finalLeg: "wrong context", wantAck: true},
		{name: "DCE style rejects wrong level", bare: true, dce: true, finalLeg: "wrong level", wantAck: true},
		{name: "DCE style rejects wrong provider", bare: true, dce: true, finalLeg: "wrong provider", wantAck: true},
		{name: "DCE style rejects trailing AP-REP bytes", bare: true, dce: true, finalLeg: "trailing bytes", wantAck: true},
		{name: "DCE style rejects wrong AP-REP enctype", bare: true, dce: true, finalLeg: "wrong enctype", wantAck: true},
		{name: "DCE style cannot complete via AUTH3", bare: true, dce: true, finalLeg: "auth3", wantAck: true},
		{name: "service principal mismatch", configure: func(opts *gssapi.AcceptOptions) {
			opts.ServiceName.NameString = []string{"host", "different.example.invalid"}
		}},
		{name: "wrong service key", configure: func(opts *gssapi.AcceptOptions) {
			opts.Keys[0].Key = bytes.Repeat([]byte{0x29}, 16)
		}},
		{name: "raw CONNECT context cannot establish privacy", level: pdu.AuthLevelPktPrivacy},
		{name: "provider is disabled by default", disabled: true},
		{name: "truncated Kerberos verifier", truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stubService{answer: []byte("Kerberos CONNECT reply")}
			dispatcher := New(service)
			options := gssapi.AcceptOptions{
				ServiceName: serviceName, ServiceRealm: realm,
				Keys:        []gssapi.ServiceKey{{EType: messages.ETypeAES128CTSHMACSHA196, Key: serviceKey}},
				ReplayCache: gssapi.NewReplayCache(),
			}
			if tc.configure != nil {
				tc.configure(&options)
			}
			// Exercise the real bind on main, where configuring the acceptor is
			// unavailable and the raw Kerberos verifier is rejected.
			if enable := reflect.ValueOf(dispatcher).MethodByName("EnableKerberos"); enable.IsValid() && !tc.disabled {
				enable.Call([]reflect.Value{reflect.ValueOf(options)})
			}
			var flags uint32
			if tc.dce {
				flags = gssapi.GSSDCEStyleFlag
			}
			token, initiator, err := gssapi.InitSecContext(gssapi.InitOptions{
				TicketRaw: ticket, SessionKey: sessionKey, SessionEType: messages.ETypeAES128CTSHMACSHA196,
				ClientName: clientName, ClientRealm: realm, Mutual: tc.mutual, Flags: flags,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.bare {
				_, token, err = gssapi.UnwrapToken(token)
				if err != nil {
					t.Fatal(err)
				}
			}
			level := tc.level
			if level == 0 {
				level = pdu.AuthLevelConnect
			}
			var bind pdu.Bind
			if _, err := bind.Unmarshal(bindRequest(t, 7, 4280, testSyntax())); err != nil {
				t.Fatal(err)
			}
			bind.SecTrailer = pdu.SecTrailer{AuthType: pdu.AuthTypeGSSKerberos, AuthLevel: level, AuthContextID: 73}
			bind.AuthValue = token
			body, err := bind.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if tc.truncated {
				trailer := len(body) - len(token) - pdu.SecTrailerSize
				body[trailer+2] += 4
				binary.LittleEndian.PutUint16(body[8:10], uint16(len(body)+4))
			}
			association := dispatcher.Open()
			defer association.Close()
			ack, err := association.Handle(body)
			if err != nil {
				t.Fatal(err)
			}
			header, err := pdu.PeekHeader(ack)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantAck {
				if header.PacketType != pdu.PacketTypeBindNak || association.Bound() != 0 {
					t.Fatalf("Kerberos unexpectedly accepted invalid credentials: packet=%s", header.PacketType)
				}
				return
			}
			if header.PacketType != pdu.PacketTypeBindAck {
				t.Fatalf("Kerberos CONNECT returned %s, want bind_ack", header.PacketType)
			}
			trailer, responseToken, err := pdu.ExtractAuthVerifier(ack)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutual || tc.dce {
				if trailer == nil || trailer.AuthType != pdu.AuthTypeGSSKerberos || trailer.AuthLevel != level ||
					trailer.AuthContextID != bind.SecTrailer.AuthContextID {
					t.Fatalf("mutual reply has no matching Kerberos verifier: %+v", trailer)
				}
				verify := initiator.AcceptAPRep
				if tc.bare {
					verify = initiator.AcceptAPRepRaw
				}
				if err := verify(responseToken); err != nil {
					t.Fatalf("server could not prove the service identity: %v", err)
				}
			} else if trailer != nil || len(responseToken) != 0 {
				t.Fatalf("non-mutual CONNECT returned an unexpected verifier")
			}
			if tc.dce {
				early, err := association.Handle(callRequest(t, 8, 0, nil))
				if err != nil || len(early) < pdu.HeaderSize || pdu.PacketType(early[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
					t.Fatalf("DCE CONNECT dispatched before mutual authentication completed: %v", err)
				}
				third, err := initiator.MakeAPRep()
				if err != nil {
					t.Fatal(err)
				}
				switch tc.finalLeg {
				case "reflected":
					third = responseToken
				case "wrong nonce":
					third = changeTestKerberosAPRepNonce(t, third, sessionKey)
				case "wrong context":
					bind.SecTrailer.AuthContextID++
				case "wrong level":
					bind.SecTrailer.AuthLevel = pdu.AuthLevelPktIntegrity
				case "wrong provider":
					bind.SecTrailer.AuthType = pdu.AuthTypeGSSNegotiate
				case "trailing bytes":
					third = append(third, 0)
				case "wrong enctype":
					var reply messages.APRep
					if _, err := reply.Unmarshal(third); err != nil {
						t.Fatal(err)
					}
					reply.EncPart.EType = messages.ETypeAES256CTSHMACSHA196
					third, err = reply.Marshal()
					if err != nil {
						t.Fatal(err)
					}
				}
				bind.AuthValue = third
				bind.Header.CallID = 9
				wire, err := bind.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				wire[2] = byte(pdu.PacketTypeAlterContext)
				wantFault := tc.finalLeg != "auth3"
				if !wantFault {
					auth3 := &pdu.Auth3{Header: pdu.NewHeader(pdu.PacketTypeAuth3, pdu.PFCFirstFrag|pdu.PFCLastFrag, 9),
						SecTrailer: bind.SecTrailer, AuthValue: third}
					wire, err = auth3.Marshal()
					if err != nil {
						t.Fatal(err)
					}
				}
				result, err := association.Handle(wire)
				if tc.finalLeg != "" {
					reply, requestErr := association.Handle(callRequest(t, 10, 0, nil))
					rejected := len(result) == 0
					if wantFault {
						rejected = len(result) >= pdu.HeaderSize && pdu.PacketType(result[2]) == pdu.PacketTypeFault
					}
					if err != nil || !rejected ||
						requestErr != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != 0 {
						t.Fatalf("invalid DCE third leg admitted a call: %v, %v", err, requestErr)
					}
					return
				}
				if err != nil || len(result) < pdu.HeaderSize || pdu.PacketType(result[2]) != pdu.PacketTypeAlterContextResp {
					t.Fatalf("valid Kerberos third leg did not complete the association: %v", err)
				}
			}
			reply, err := association.Handle(callRequest(t, 8, 0, []byte("first call")))
			if err != nil {
				t.Fatal(err)
			}
			var response pdu.Response
			if _, err := response.Unmarshal(reply); err != nil || !bytes.Equal(response.Stub, service.answer) {
				t.Fatalf("verified Kerberos CONNECT call did not dispatch: %v", err)
			}
			request := callRequest(t, 11, 0, []byte("hello"))
			token = make([]byte, 16)
			trailer = &pdu.SecTrailer{AuthType: bind.SecTrailer.AuthType, AuthLevel: pdu.AuthLevelConnect,
				AuthContextID: bind.SecTrailer.AuthContextID, AuthPadLength: 3}
			request = append(request, make([]byte, trailer.AuthPadLength)...)
			trailerOffset := len(request)
			request = append(request, trailer.Marshal()...)
			request = append(request, token...)
			binary.LittleEndian.PutUint16(request[8:10], uint16(len(request)))
			binary.LittleEndian.PutUint16(request[10:12], uint16(len(token)))
			reply, err = association.Handle(request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := response.Unmarshal(reply); err != nil || !bytes.Equal(response.Stub, service.answer) ||
				!bytes.Equal(service.lastStub, []byte("hello")) {
				t.Fatalf("matching CONNECT verifier did not dispatch the unpadded stub: %v", err)
			}
			request[trailerOffset+1] = pdu.AuthLevelPktPrivacy
			calls := service.callCount()
			reply, err = association.Handle(request)
			if err != nil || len(reply) < pdu.HeaderSize || pdu.PacketType(reply[2]) != pdu.PacketTypeFault || service.callCount() != calls {
				t.Fatalf("CONNECT dispatched plaintext whose verifier claims privacy: %v", err)
			}
			replay := dispatcher.Open()
			defer replay.Close()
			nak, err := replay.Handle(body)
			if err != nil || len(nak) < pdu.HeaderSize || pdu.PacketType(nak[2]) != pdu.PacketTypeBindNak || replay.Bound() != 0 {
				t.Fatalf("Kerberos CONNECT accepted a replayed authenticator: %v", err)
			}
		})
	}
}

func changeTestKerberosAPRepNonce(t *testing.T, raw, sessionKey []byte) []byte {
	t.Helper()
	var reply messages.APRep
	if _, err := reply.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	enc := &reply.EncPart
	plain, err := kerbcrypto.Decrypt(enc.EType, sessionKey, kerbcrypto.KeyUsageAPRepEncPart, enc.Cipher)
	if err != nil {
		t.Fatal(err)
	}
	var part messages.EncAPRepPart
	if _, err := part.Unmarshal(plain); err != nil {
		t.Fatal(err)
	}
	part.SeqNumber ^= 1
	plain, err = part.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	enc.Cipher, err = kerbcrypto.Encrypt(enc.EType, sessionKey, kerbcrypto.KeyUsageAPRepEncPart, plain)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := reply.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func testKerberosServiceTicket(t *testing.T, now time.Time, serviceName, clientName messages.PrincipalName, realm string, serviceKey, sessionKey []byte) []byte {
	t.Helper()
	const etype = messages.ETypeAES128CTSHMACSHA196
	part := messages.EncTicketPart{
		Flags: messages.NewKerberosFlags(),
		Key:   messages.EncryptionKey{KeyType: etype, KeyValue: sessionKey},
		CName: clientName, CRealm: realm, AuthTime: now, EndTime: now.Add(time.Hour),
	}
	plaintext, err := part.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := kerbcrypto.Encrypt(etype, serviceKey, kerbcrypto.KeyUsageKDCRepTicket, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	ticket := messages.Ticket{
		TktVno: messages.KerberosV5, Realm: realm, SName: serviceName,
		EncPart: messages.EncryptedData{EType: etype, Cipher: ciphertext},
	}
	raw, err := ticket.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
