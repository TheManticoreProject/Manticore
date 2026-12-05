package client

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestRPCHeaderSigningFollowsKerberosProviderCapability(t *testing.T) {
	for _, tc := range []struct {
		name      string
		authType  uint8
		level     uint8
		provider  SecurityContext
		wantOffer bool
	}{
		{"native connect", pdu.AuthTypeGSSKerberos, pdu.AuthLevelConnect, &kerberosSecurityContext{ctx: &gssapi.SecContext{}}, false},
		{"native integrity", pdu.AuthTypeGSSNegotiate, pdu.AuthLevelPktIntegrity, &kerberosSecurityContext{ctx: &gssapi.SecContext{}, spnego: true}, false},
		{"native privacy", pdu.AuthTypeGSSNegotiate, pdu.AuthLevelPktPrivacy, &kerberosSecurityContext{ctx: &gssapi.SecContext{}, spnego: true}, false},
		{"custom negotiate", pdu.AuthTypeGSSNegotiate, pdu.AuthLevelPktPrivacy, &fakeSecCtx{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
			ft.queue(bindAckWithFlags(t, pdu.PFCSupportHeaderSign))
			c := NewClient(ft)
			c.EnableHeaderSigning()
			if err := c.SetAuthProvider(tc.authType, tc.level, tc.provider, []byte{1}); err != nil {
				t.Fatal(err)
			}
			if err := c.Bind(testSyntax()); err != nil {
				t.Fatal(err)
			}
			var bind pdu.Bind
			if _, err := bind.Unmarshal(ft.sent[0]); err != nil {
				t.Fatal(err)
			}
			if got := bind.Header.PacketFlags.Has(pdu.PFCSupportHeaderSign); got != tc.wantOffer {
				t.Errorf("bind PFC_SUPPORT_HEADER_SIGN = %v, want %v", got, tc.wantOffer)
			}
			if got := c.HeaderSigningSupported(); got != tc.wantOffer {
				t.Errorf("HeaderSigningSupported() = %v, want %v", got, tc.wantOffer)
			}
		})
	}
}

func TestRPCNTLMOffersHeaderSigningAfterKerberosConfiguration(t *testing.T) {
	ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
	c := NewClient(ft)
	kerberos := &kerberosSecurityContext{ctx: &gssapi.SecContext{}, spnego: true}
	if err := c.SetAuthProvider(pdu.AuthTypeGSSNegotiate, pdu.AuthLevelPktPrivacy, kerberos, []byte{1}); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials("CORP", "alice", "test-password", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetAuth(pdu.AuthTypeNTLMSSP, pdu.AuthLevelPktIntegrity, creds); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(testSyntax()); err == nil || len(ft.sent) != 1 {
		t.Fatalf("Bind error = %v, sent %d PDUs, want one bind followed by a missing reply", err, len(ft.sent))
	}
	hdr, err := pdu.PeekHeader(ft.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	trailer, _, err := pdu.ExtractAuthVerifier(ft.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	if trailer == nil || trailer.AuthType != pdu.AuthTypeNTLMSSP {
		t.Fatalf("bind security trailer = %+v, want NTLMSSP", trailer)
	}
	if !hdr.PacketFlags.Has(pdu.PFCSupportHeaderSign) {
		t.Error("NTLM bind after Kerberos configuration omitted PFC_SUPPORT_HEADER_SIGN")
	}
}
