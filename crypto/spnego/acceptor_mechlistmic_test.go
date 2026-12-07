package spnego

import (
	"encoding/asn1"
	"errors"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/security"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
)

func TestAcceptorVerifiesMechListMIC(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantMIC   bool
		wantError bool
	}{
		{name: "valid", wantMIC: true},
		{name: "valid with key exchange", wantMIC: true},
		{name: "GSS-wrapped authenticate", wantMIC: true},
		{name: "wrong direction", wantError: true},
		{name: "truncated MIC", wantError: true},
		{name: "empty MIC", wantError: true},
		{name: "modified mechanism list", wantError: true},
		{name: "optional MIC omitted"},
		{name: "raw NTLM"},
		{name: "keyless acceptor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := NewAcceptContext("LAB", challenge.TargetTypeDomain, serverTargetInfo(t, nil))
			if tc.name != "keyless acceptor" {
				ctx.CredentialLookup = lookupFor(testDomain, testUsername, testPassword, nil)
			}
			client := NewAuthContext(AuthTypeNTLM, testDomain, testUsername, testPassword, testWorkstation, true)
			v := version.DefaultVersion()
			negotiateFlags := clientNegotiateFlags
			if tc.name == "valid with key exchange" {
				negotiateFlags |= flags.NTLMSSP_NEGOTIATE_KEY_EXCH
			}
			negotiate, err := client.CreateNegotiateToken(negotiateFlags, &v)
			if err != nil {
				t.Fatal(err)
			}
			init, err := ParseNegTokenInit(negotiate)
			if err != nil {
				t.Fatal(err)
			}

			// Include another OID to ensure the acceptor signs the full offer.
			init.MechTypes = append(init.MechTypes, KerberosOID)
			client.MechListDER, err = MarshalMechTypeList(init.MechTypes)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "modified mechanism list" {
				init.MechTypes[1] = SpnegoOID
			}
			negotiate, err = init.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "raw NTLM" {
				negotiate = init.MechToken
			}

			challengeToken, err := ctx.AcceptNegotiateToken(negotiate)
			if err != nil {
				t.Fatal(err)
			}
			authenticate, err := client.CreateAuthenticateTokenFromChallengeToken(challengeToken)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "valid with key exchange" && !client.authenticateFlags.HasFlag(flags.NTLMSSP_NEGOTIATE_KEY_EXCH) {
				t.Fatal("fixture did not negotiate key exchange")
			}
			response, err := parseFinalNegTokenResp(authenticate)
			if err != nil {
				t.Fatal(err)
			}
			if len(response.MechListMIC) != security.SignatureSize {
				t.Fatalf("initiator MIC length = %d, want %d", len(response.MechListMIC), security.SignatureSize)
			}
			response.SuppressNegState = true
			switch tc.name {
			case "optional MIC omitted", "empty MIC":
				response.MechListMIC = nil
			case "wrong direction":
				sec, err := security.NewAcceptorContext(client.SessionKey, client.authenticateFlags)
				if err != nil {
					t.Fatal(err)
				}
				sig := sec.Sign(client.MechListDER)
				response.MechListMIC = sig[:]
			case "truncated MIC":
				response.MechListMIC = response.MechListMIC[:len(response.MechListMIC)-1]
			}
			wire, err := response.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "empty MIC" {
				var sequence asn1.RawValue
				if _, err := asn1.Unmarshal(wire, &sequence); err != nil {
					t.Fatal(err)
				}
				sequence.FullBytes = nil
				sequence.Bytes = append(sequence.Bytes, 0xa3, 0x02, 0x04, 0x00)
				wire, err = asn1.Marshal(sequence)
				if err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "raw NTLM":
				authenticate = response.ResponseToken
			case "GSS-wrapped authenticate":
				authenticate, err = wrapSPNEGO(wire)
			default:
				blob := SecurityBlob{Data: wire}
				authenticate, err = blob.Marshal()
			}
			if err != nil {
				t.Fatal(err)
			}

			if err := ctx.AcceptAuthenticateToken(authenticate); err != nil {
				t.Fatal(err)
			}
			err = ctx.Verify()
			switch {
			case tc.wantError:
				if err == nil || ctx.Verified || len(ctx.GetSessionKey()) != 0 {
					t.Fatalf("Verify() = %v, verified = %t, key length = %d, want refusal without a key", err, ctx.Verified, len(ctx.GetSessionKey()))
				}
			case tc.name == "keyless acceptor":
				if !errors.Is(err, ErrCaptureOnly) {
					t.Fatalf("Verify() = %v, want ErrCaptureOnly", err)
				}
			case err != nil:
				t.Fatalf("Verify() = %v", err)
			}

			completion, err := ctx.CompletionToken()
			if err != nil {
				t.Fatal(err)
			}
			final, err := parseFinalNegTokenResp(completion)
			if err != nil {
				t.Fatal(err)
			}
			wantLength := 0
			if tc.wantMIC {
				wantLength = security.SignatureSize
			}
			if len(final.MechListMIC) != wantLength {
				t.Fatalf("acceptor MIC length = %d, want %d", len(final.MechListMIC), wantLength)
			}
			if tc.wantMIC {
				if err := client.VerifyServerMechListMIC(completion); err != nil {
					t.Fatalf("verify acceptor MIC: %v", err)
				}
			}
		})
	}
}

func TestAcceptorRejectsMismatchedOptimisticNTLM(t *testing.T) {
	client := NewAuthContext(AuthTypeNTLM, testDomain, testUsername, testPassword, testWorkstation, true)
	v := version.DefaultVersion()
	negotiate, err := client.CreateNegotiateToken(clientNegotiateFlags, &v)
	if err != nil {
		t.Fatal(err)
	}
	init, err := ParseNegTokenInit(negotiate)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		mechs []asn1.ObjectIdentifier
	}{
		{"NTLM offered second", []asn1.ObjectIdentifier{KerberosOID, NtlmOID}},
		{"NTLM not offered", []asn1.ObjectIdentifier{KerberosOID}},
		{"empty offer", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer := *init
			offer.MechTypes = tc.mechs
			token, err := offer.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			acceptor := NewAcceptContext("LAB", challenge.TargetTypeDomain, serverTargetInfo(t, nil))
			if _, err := acceptor.AcceptNegotiateToken(token); err == nil {
				t.Fatal("accepted an optimistic NTLM token when NTLM was not offered first")
			}
		})
	}
}

func TestAcceptorClearsVerificationWhenRecordingAnotherAuthenticate(t *testing.T) {
	ctx := NewAcceptContext("LAB", challenge.TargetTypeDomain, serverTargetInfo(t, nil))
	ctx.CredentialLookup = lookupFor(testDomain, testUsername, testPassword, nil)
	runExchange(t, ctx)
	if err := ctx.Verify(); err != nil {
		t.Fatal(err)
	}

	response, err := parseFinalNegTokenResp(ctx.RawAuthenticateToken)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.MechListMIC) != security.SignatureSize {
		t.Fatal("fixture did not send an NTLM signature")
	}
	response.MechListMIC[4] ^= 1
	response.SuppressNegState = true
	wire, err := response.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	blob := SecurityBlob{Data: wire}
	token, err := blob.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := ctx.AcceptAuthenticateToken(token); err != nil {
		t.Fatal(err)
	}
	if ctx.Verified || len(ctx.GetSessionKey()) != 0 {
		t.Fatal("recording a new AUTHENTICATE retained the previous verification")
	}
	if err := ctx.Verify(); err == nil {
		t.Fatal("Verify accepted the corrupted MIC")
	}
	completion, err := ctx.CompletionToken()
	if err != nil {
		t.Fatal(err)
	}
	final, err := parseFinalNegTokenResp(completion)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.MechListMIC) != 0 {
		t.Fatal("completion still contains the MIC from the previous verification")
	}
}
