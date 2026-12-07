package spnego

import "testing"

func TestVerifyServerMechListMICRejectsMalformedSuppliedMIC(t *testing.T) {
	ctx := authContextForMIC(t)
	for _, tc := range []struct {
		name  string
		token []byte
	}{
		{
			name:  "empty OCTET STRING",
			token: []byte{0xa1, 0x0b, 0x30, 0x09, 0xa0, 0x03, 0x0a, 0x01, 0x00, 0xa3, 0x02, 0x04, 0x00},
		},
		{
			name:  "non-OCTET STRING",
			token: []byte{0xa1, 0x0c, 0x30, 0x0a, 0xa0, 0x03, 0x0a, 0x01, 0x00, 0xa3, 0x03, 0x02, 0x01, 0x00},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ctx.VerifyServerMechListMIC(tc.token); err == nil {
				t.Fatal("an invalid mechListMIC field was accepted")
			}
		})
	}
}
