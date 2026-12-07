package client

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestRPCNTLMRequestsKeyExchangeForProtectedCalls(t *testing.T) {
	const domain, user, password = "CORP", "alice", "Passw0rd!"
	creds, err := credentials.NewCredentials(domain, user, password, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := targetinfo.BuildServerTargetInfo("SERVER01", domain, "server01.corp.local", "corp.local", []byte{4, 3, 2, 1, 0, 0, 0, 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name        string
		level       uint8
		offerKey    bool
		declineKey  bool
		keyWireSize int
	}{
		{"connect", pdu.AuthLevelConnect, false, false, 0},
		{"call", pdu.AuthLevelCall, true, false, 16},
		{"packet", pdu.AuthLevelPkt, true, false, 16},
		{"integrity", pdu.AuthLevelPktIntegrity, true, false, 16},
		{"privacy", pdu.AuthLevelPktPrivacy, true, false, 16},
		{"server declines", pdu.AuthLevelPktPrivacy, true, true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ft := &fakeTransport{maxXmit: 4280, maxRecv: 4280}
			c := NewClient(ft)
			if err := c.SetAuth(pdu.AuthTypeNTLMSSP, tt.level, creds); err != nil {
				t.Fatal(err)
			}
			offer, err := c.negotiateToken()
			if err != nil {
				t.Fatal(err)
			}
			server := spnego.NewAcceptContext(domain, challenge.TargetTypeDomain, info)
			server.CredentialLookup = func(gotDomain, gotUser string) ([16]byte, bool) {
				return nt.NTHash(password), gotDomain == domain && gotUser == user
			}
			if _, err := server.AcceptNegotiateToken(offer); err != nil {
				t.Fatal(err)
			}
			if got := server.Negotiate.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_KEY_EXCH); got != tt.offerKey {
				t.Errorf("NEGOTIATE KEY_EXCH = %v, want %v", got, tt.offerKey)
			}
			if tt.declineKey {
				server.Challenge.NegotiateFlags &^= flags.NTLMSSP_NEGOTIATE_KEY_EXCH
				server.ChallengeMessageBytes, err = server.Challenge.Marshal()
				if err != nil {
					t.Fatal(err)
				}
			}
			trailer := pdu.SecTrailer{AuthType: pdu.AuthTypeNTLMSSP, AuthLevel: c.authLevel}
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
			if got := auth.NegotiateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_KEY_EXCH); got != (tt.keyWireSize != 0) || len(auth.EncryptedRandomSessionKey) != tt.keyWireSize {
				t.Errorf("AUTH3 KEY_EXCH = %v, EncryptedRandomSessionKey is %d bytes, want %d bytes", got, len(auth.EncryptedRandomSessionKey), tt.keyWireSize)
			}
			if err := server.Verify(); err != nil {
				t.Fatalf("verify AUTH3 and MIC: %v", err)
			}
			if !auth.NeedsMIC || len(server.SessionKey) != 16 || !bytes.Equal(c.sessionKey, server.SessionKey) {
				t.Fatal("RPC client and acceptor did not establish the same 16-byte session key with a verified handshake MIC")
			}
		})
	}
}
