package server

import (
	"bytes"
	"encoding/asn1"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestSessionSetupProtectsSPNEGONTLMFallback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantFinal nt_status.NT_STATUS
	}{
		{"original list", nt_status.NT_STATUS_SUCCESS},
		{"missing MIC", nt_status.NT_STATUS_LOGON_FAILURE},
		{"shorter list", nt_status.NT_STATUS_LOGON_FAILURE},
		{"corrupt MIC", nt_status.NT_STATUS_LOGON_FAILURE},
		{"omitted MIC with sealing", nt_status.NT_STATUS_LOGON_FAILURE},
		{"integrity not negotiated", nt_status.NT_STATUS_SUCCESS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := spnegoFallbackConnection(t)
			client := spnego.NewAuthContext(spnego.AuthTypeNTLM, "LAB", "alice", "Passw0rd!", "CLIENT", true)
			offer := spnego.NegTokenInit{
				MechTypes: []asn1.ObjectIdentifier{spnego.KerberosOID, spnego.NtlmOID},
				MechToken: []byte{0x01, 0x02}, // opaque to a server without Kerberos
			}
			initial, err := offer.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			id, selection, status := sendFallbackSessionSetup(t, conn, 0, initial)
			if id == 0 || status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
				t.Fatalf("initial setup: session id %d, status %v", id, status)
			}
			choice := parseFallbackResponse(t, selection)
			if choice.NegState != spnego.NegStateRequestMIC || !choice.SupportedMech.Equal(spnego.NtlmOID) || len(choice.ResponseToken) != 0 {
				t.Errorf("selection state = %v, mechanism = %v, mechanism bytes = %d, want request-mic with NTLM and no mechanism token", choice.NegState, choice.SupportedMech, len(choice.ResponseToken))
			}

			negotiateFlags := flags.NTLMSSP_NEGOTIATE_UNICODE | flags.NTLMSSP_NEGOTIATE_NTLM |
				flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY | flags.NTLMSSP_NEGOTIATE_128
			switch tc.name {
			case "integrity not negotiated":
			case "omitted MIC with sealing":
				negotiateFlags |= flags.NTLMSSP_NEGOTIATE_SEAL | flags.NTLMSSP_NEGOTIATE_KEY_EXCH
			default:
				negotiateFlags |= flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_KEY_EXCH
			}
			_, err = client.CreateNegotiateToken(negotiateFlags, nil)
			if err != nil {
				t.Fatal(err)
			}
			mechs := offer.MechTypes
			if tc.name == "shorter list" {
				mechs = []asn1.ObjectIdentifier{spnego.NtlmOID}
			}
			client.MechListDER, err = spnego.MarshalMechTypeList(mechs)
			if err != nil {
				t.Fatal(err)
			}
			negotiate := encodeFallbackResponse(t, &spnego.NegTokenResp{
				SuppressNegState: true,
				ResponseToken:    client.NegotiateMessageBytes,
			})
			_, challenge, status := sendFallbackSessionSetup(t, conn, id, negotiate)
			if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
				t.Fatalf("challenge status = %v", status)
			}
			challengeResp := parseFallbackResponse(t, challenge)
			if len(challengeResp.SupportedMech) != 0 {
				t.Errorf("challenge repeated supportedMech %v", challengeResp.SupportedMech)
			}

			// The initiator already learned the mechanism from the first reply.
			// Supply it to the NTLM-only client helper while building AUTHENTICATE.
			challengeResp.SupportedMech = spnego.NtlmOID
			challenge = encodeFallbackResponse(t, challengeResp)
			auth, err := client.CreateAuthenticateTokenFromChallengeToken(challenge)
			if err != nil {
				t.Fatal(err)
			}
			authResp := parseFallbackResponse(t, auth)
			if len(authResp.MechListMIC) != security.SignatureSize {
				t.Fatalf("fixture MIC length = %d, want %d", len(authResp.MechListMIC), security.SignatureSize)
			}
			authResp.SuppressNegState = true
			switch tc.name {
			case "missing MIC", "omitted MIC with sealing", "integrity not negotiated":
				authResp.MechListMIC = nil
			case "corrupt MIC":
				authResp.MechListMIC[4] ^= 1
			}
			_, completion, status := sendFallbackSessionSetup(t, conn, id, encodeFallbackResponse(t, authResp))
			if status != tc.wantFinal {
				t.Fatalf("final status = %v, want %v", status, tc.wantFinal)
			}
			if status != nt_status.NT_STATUS_SUCCESS {
				if conn.sessions[id] != nil {
					t.Fatal("authentication failure retained the session")
				}
				return
			}
			if session := conn.sessions[id]; session == nil || !session.established || !bytes.Equal(session.signingKey, client.SessionKey) {
				t.Fatal("session was not established with the authenticated key")
			}
			reply := parseFallbackResponse(t, completion)
			wantMICLength := security.SignatureSize
			if tc.name == "integrity not negotiated" {
				wantMICLength = 0
			}
			if reply.NegState != spnego.NegStateAcceptCompleted || len(reply.SupportedMech) != 0 || len(reply.MechListMIC) != wantMICLength {
				t.Fatalf("completion state = %v, mechanism = %v, MIC length = %d", reply.NegState, reply.SupportedMech, len(reply.MechListMIC))
			}
			if err := client.VerifyServerMechListMIC(completion); err != nil {
				t.Fatalf("verify acceptor MIC: %v", err)
			}
		})
	}
}

func TestSessionSetupRequiresAnOfferedAlternativeForNTLMFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mechs []asn1.ObjectIdentifier
	}{
		{"NTLM not offered", []asn1.ObjectIdentifier{spnego.KerberosOID}},
		{"invalid optimistic NTLM token", []asn1.ObjectIdentifier{spnego.NtlmOID, spnego.KerberosOID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := spnegoFallbackConnection(t)
			offer := spnego.NegTokenInit{MechTypes: tc.mechs, MechToken: []byte{0x01, 0x02}}
			initial, err := offer.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			id, reply, status := sendFallbackSessionSetup(t, conn, 0, initial)
			if status != nt_status.NT_STATUS_LOGON_FAILURE || conn.sessions[id] != nil || len(reply) != 0 {
				t.Fatalf("status %v, active sessions %d, reply length %d", status, len(conn.sessions), len(reply))
			}
		})
	}
}

func TestSessionSetupRejectsNewOfferDuringNTLMFallback(t *testing.T) {
	initial, err := (&spnego.NegTokenInit{
		MechTypes: []asn1.ObjectIdentifier{spnego.KerberosOID, spnego.NtlmOID},
		MechToken: []byte{0x01, 0x02},
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	client := spnego.NewAuthContext(spnego.AuthTypeNTLM, "LAB", "alice", "Passw0rd!", "CLIENT", true)
	direct, err := client.CreateNegotiateToken(flags.NTLMSSP_NEGOTIATE_UNICODE|flags.NTLMSSP_NEGOTIATE_NTLM, nil)
	if err != nil {
		t.Fatal(err)
	}
	alternative, err := (&spnego.NegTokenInit{
		MechTypes: []asn1.ObjectIdentifier{spnego.MSKerberosOID, spnego.NtlmOID},
		MechToken: []byte{0x03, 0x04},
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		token []byte
	}{
		{"direct NTLM offer", direct},
		{"replacement fallback offer", alternative},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := spnegoFallbackConnection(t)
			id, _, status := sendFallbackSessionSetup(t, conn, 0, initial)
			if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
				t.Fatalf("initial setup status = %v", status)
			}
			_, reply, status := sendFallbackSessionSetup(t, conn, id, tc.token)
			if status != nt_status.NT_STATUS_INVALID_PARAMETER || conn.sessions[id] != nil || len(reply) != 0 {
				t.Fatalf("new offer during fallback: status %v, active sessions %d, reply length %d", status, len(conn.sessions), len(reply))
			}
		})
	}
}

func spnegoFallbackConnection(t *testing.T) *Connection {
	t.Helper()
	srv, err := NewServer(Config{
		ServerName: "SERVER01",
		DomainName: "LAB",
		Authenticator: func(domain, username string) ([16]byte, bool) {
			return nt.NTHash("Passw0rd!"), domain == "LAB" && username == "alice"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return &Connection{
		server:   srv,
		dialect:  dialects.SMB2_DIALECT_2_1_0,
		remote:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)},
		sessions: make(map[uint64]*Session),
	}
}

func sendFallbackSessionSetup(t *testing.T, conn *Connection, id uint64, token []byte) (uint64, []byte, nt_status.NT_STATUS) {
	t.Helper()
	setup := commands.NewSessionSetupRequest()
	setup.SecurityBuffer = token
	h := header.NewHeader()
	h.SessionId = id
	resp := &response{}
	status := conn.sessionSetup(&request{header: h, command: setup}, resp)
	if resp.session == nil {
		t.Fatalf("SESSION_SETUP did not associate a session for status %v", status)
	}
	return resp.session.id, resp.command.(*commands.SessionSetupResponse).SecurityBuffer, status
}

func parseFallbackResponse(t *testing.T, token []byte) *spnego.NegTokenResp {
	t.Helper()
	var blob spnego.SecurityBlob
	if _, err := blob.Unmarshal(token); err != nil {
		t.Fatal(err)
	}
	resp := &spnego.NegTokenResp{}
	if _, err := resp.Unmarshal(blob.Data); err != nil {
		t.Fatal(err)
	}
	return resp
}

func encodeFallbackResponse(t *testing.T, resp *spnego.NegTokenResp) []byte {
	t.Helper()
	wire, err := resp.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	blob := spnego.SecurityBlob{Data: wire}
	token, err := blob.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return token
}
