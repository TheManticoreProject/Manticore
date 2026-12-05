package client

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestRPCNTLMAuthenticateKeepsVersionlessOffer(t *testing.T) {
	const domain, user, password = "CORP", "alice", "Passw0rd!"
	info, err := targetinfo.BuildServerTargetInfo("SERVER01", domain, "server01.corp.local", "corp.local", []byte{4, 3, 2, 1, 0, 0, 0, 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, password, hash string }{
		{"password", password, ""},
		{"NT hash", "", ":" + nt.NTHashHex(password)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			creds, err := credentials.NewCredentials(domain, user, tt.password, tt.hash)
			if err != nil {
				t.Fatal(err)
			}
			ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
			c := NewClient(ft)
			if err := c.SetAuth(pdu.AuthTypeNTLMSSP, pdu.AuthLevelPktPrivacy, creds); err != nil {
				t.Fatal(err)
			}
			offer, err := c.negotiateToken()
			if err != nil {
				t.Fatal(err)
			}
			server := spnego.NewAcceptContext(domain, challenge.TargetTypeDomain, info)
			v := version.DefaultVersion()
			server.Version = &v
			server.CredentialLookup = func(gotDomain, gotUser string) ([16]byte, bool) {
				return nt.NTHash(password), strings.EqualFold(gotDomain, domain) && strings.EqualFold(gotUser, user)
			}
			if _, err := server.AcceptNegotiateToken(offer); err != nil {
				t.Fatal(err)
			}
			if server.Negotiate.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || !server.Challenge.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) {
				t.Fatal("expected a versionless initiator offer and a versioned server challenge")
			}

			trailer := pdu.SecTrailer{AuthType: pdu.AuthTypeNTLMSSP, AuthLevel: pdu.AuthLevelPktPrivacy}
			ack := append(bindAckBytes(t, 4280, 4280), trailer.Marshal()...)
			ack = append(ack, server.ChallengeMessageBytes...)
			binary.LittleEndian.PutUint16(ack[8:10], uint16(len(ack)))
			binary.LittleEndian.PutUint16(ack[10:12], uint16(len(server.ChallengeMessageBytes)))
			if _, err := c.completeAuth(ack); err != nil {
				t.Fatal(err)
			}
			if len(ft.sent) != 1 {
				t.Fatalf("sent %d PDUs, want one AUTH3", len(ft.sent))
			}
			_, raw, err := pdu.ExtractAuthVerifier(ft.sent[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AcceptAuthenticateToken(raw); err != nil {
				t.Fatal(err)
			}
			auth := server.Authenticate
			if auth.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_VERSION) || auth.Version != nil {
				t.Errorf("AUTH3 advertised a client version despite the versionless offer, flags=%#x", uint32(auth.NegotiateFlags))
			}
			if !bytes.Equal(raw[64:72], make([]byte, 8)) || auth.MICOffset != 72 || auth.DomainNameFields.BufferOffset != 88 {
				t.Errorf("AUTH3 needs a zero Version slot before the MIC, got %x, MIC at %d, payload at %d",
					raw[64:72], auth.MICOffset, auth.DomainNameFields.BufferOffset)
			}
			if !auth.AnnouncesMIC() || !auth.NeedsMIC {
				t.Fatal("AUTH3 did not carry the NTLM MIC")
			}
			if err := server.Verify(); err != nil {
				t.Fatalf("verify AUTH3 and MIC: %v", err)
			}
			if c.sec == nil || !bytes.Equal(c.sessionKey, server.SessionKey) {
				t.Fatal("packet privacy context did not retain the verified session key")
			}
		})
	}
}
