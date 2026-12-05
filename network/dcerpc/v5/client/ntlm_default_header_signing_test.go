package client

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestNativeNTLMOffersHeaderSigningAtIntegrityAndPrivacy(t *testing.T) {
	creds, err := credentials.NewCredentials("CORP", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	offer, err := negotiate.CreateNegotiateMessage("", "", rpcNTLMNegotiateFlags, nil)
	if err != nil {
		t.Fatal(err)
	}
	challengeMsg, err := challenge.CreateChallengeMessage(offer, [8]byte{1, 2, 3, 4}, "CORP", challenge.TargetTypeDomain, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ntlmChallenge := mustMarshal(t, challengeMsg)

	for _, tt := range []struct {
		name        string
		level       uint8
		serverFlags pdu.PFCFlags
		wantOffer   bool
		wantAck     bool
	}{
		{"connect", pdu.AuthLevelConnect, pdu.PFCSupportHeaderSign, false, false},
		{"packet", pdu.AuthLevelPkt, pdu.PFCSupportHeaderSign, false, false},
		{"integrity", pdu.AuthLevelPktIntegrity, pdu.PFCSupportHeaderSign, true, true},
		{"privacy", pdu.AuthLevelPktPrivacy, pdu.PFCSupportHeaderSign, true, true},
		{"peer declines", pdu.AuthLevelPktPrivacy, 0, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
			c := NewClient(ft)
			if err := c.SetAuth(pdu.AuthTypeNTLMSSP, tt.level, creds); err != nil {
				t.Fatal(err)
			}
			trailer := pdu.SecTrailer{AuthType: pdu.AuthTypeNTLMSSP, AuthLevel: tt.level}
			reply := append(bindAckWithFlags(t, tt.serverFlags), trailer.Marshal()...)
			reply = append(reply, ntlmChallenge...)
			binary.LittleEndian.PutUint16(reply[8:10], uint16(len(reply)))
			binary.LittleEndian.PutUint16(reply[10:12], uint16(len(ntlmChallenge)))
			ft.queue(reply)

			if err := c.Bind(testSyntax()); err != nil {
				t.Fatal(err)
			}
			var bind pdu.Bind
			if _, err := bind.Unmarshal(ft.sent[0]); err != nil {
				t.Fatal(err)
			}
			if got := bind.Header.PacketFlags.Has(pdu.PFCSupportHeaderSign); got != tt.wantOffer {
				t.Errorf("bind PFC_SUPPORT_HEADER_SIGN = %v, want %v", got, tt.wantOffer)
			}
			if got := c.HeaderSigningSupported(); got != tt.wantAck {
				t.Errorf("HeaderSigningSupported = %v, want %v", got, tt.wantAck)
			}
			if len(ft.sent) != 2 || len(c.SessionKey()) != 16 {
				t.Error("expected a completed NTLM AUTH3 and a session key")
			}
		})
	}
}

func TestCustomRPCProviderDoesNotInheritNativeNTLMHeaderSigning(t *testing.T) {
	ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
	ft.queue(bindAckWithFlags(t, pdu.PFCSupportHeaderSign))
	c := NewClient(ft)
	creds, err := credentials.NewCredentials("CORP", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetAuth(pdu.AuthTypeNTLMSSP, pdu.AuthLevelPktPrivacy, creds); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAuthProvider(pdu.AuthTypeNetlogon, pdu.AuthLevelPktPrivacy, &fakeSecCtx{}, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(testSyntax()); err != nil {
		t.Fatal(err)
	}
	hdr, err := pdu.PeekHeader(ft.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	if hdr.PacketFlags.Has(pdu.PFCSupportHeaderSign) || c.HeaderSigningSupported() {
		t.Error("custom provider acquired automatic NTLM header signing")
	}
}

func TestRPCProviderWithoutNativeNTLMCredentialsDoesNotOfferHeaderSigning(t *testing.T) {
	ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
	c := NewClient(ft)
	if err := c.SetAuthProvider(pdu.AuthTypeNTLMSSP, pdu.AuthLevelPktPrivacy, &fakeSecCtx{}, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(testSyntax()); err == nil || len(ft.sent) != 1 {
		t.Fatalf("Bind error = %v, sent %d PDUs, want one bind followed by a missing reply", err, len(ft.sent))
	}
	hdr, err := pdu.PeekHeader(ft.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	if hdr.PacketFlags.Has(pdu.PFCSupportHeaderSign) {
		t.Error("provider without native NTLM credentials offered header signing")
	}
}
