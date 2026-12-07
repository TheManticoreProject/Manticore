package server

import (
	"bytes"
	"encoding/asn1"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
)

func TestSMB2NegotiateReturnsConfiguredMechanismsAndServerHint(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kerberos  *gssapi.AcceptOptions
		wantMechs []asn1.ObjectIdentifier
	}{
		{"NTLM only", nil, []asn1.ObjectIdentifier{{1, 3, 6, 1, 4, 1, 311, 2, 2, 10}}},
		{"Kerberos configured", &gssapi.AcceptOptions{}, []asn1.ObjectIdentifier{
			{1, 2, 840, 48018, 1, 2, 2}, {1, 2, 840, 113554, 1, 2, 2}, {1, 3, 6, 1, 4, 1, 311, 2, 2, 10},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &Connection{server: &Server{config: Config{Kerberos: tc.kerberos}}}
			resp := conn.negotiateResponse(dialects.SMB2_DIALECT_3_1_1, nil)

			var wrapper asn1.RawValue
			remaining, err := asn1.Unmarshal(resp.SecurityBuffer, &wrapper)
			if err != nil || len(remaining) != 0 || !wrapper.IsCompound || wrapper.Class != asn1.ClassApplication || wrapper.Tag != 0 {
				t.Fatalf("invalid GSS header: %v, %x", err, resp.SecurityBuffer)
			}
			var gssOID asn1.ObjectIdentifier
			remaining, err = asn1.Unmarshal(wrapper.Bytes, &gssOID)
			if err != nil || !gssOID.Equal(asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 2}) {
				t.Fatalf("invalid SPNEGO OID: %s, %v", gssOID, err)
			}
			var token struct {
				MechTypes []asn1.ObjectIdentifier `asn1:"explicit,tag:0"`
				NegHints  asn1.RawValue           `asn1:"optional,tag:3"`
			}
			rest, err := asn1.UnmarshalWithParams(remaining, &token, "explicit,tag:0")
			if err != nil || len(rest) != 0 {
				t.Fatalf("invalid NegTokenInit2: %v", err)
			}
			if len(token.MechTypes) != len(tc.wantMechs) {
				t.Fatalf("mechanisms = %v, want %v", token.MechTypes, tc.wantMechs)
			}
			for i, mech := range token.MechTypes {
				if !mech.Equal(tc.wantMechs[i]) {
					t.Errorf("mechanism %d = %v, want %v", i, mech, tc.wantMechs[i])
				}
			}
			want := append([]byte{0xa3, 0x2a, 0x30, 0x28, 0xa0, 0x26, 0x1b, 0x24}, "not_defined_in_RFC4178@please_ignore"...)
			if !bytes.Equal(token.NegHints.FullBytes, want) {
				t.Errorf("NegHints = %x, want %x", token.NegHints.FullBytes, want)
			}
		})
	}
}
