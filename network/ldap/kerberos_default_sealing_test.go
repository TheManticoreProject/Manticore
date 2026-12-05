package ldap

import "testing"

func TestKerberosLDAPDefaultSecurityLayer(t *testing.T) {
	offer := serverOffer(saslLayerNone|saslLayerIntegrity|saslLayerConfidentiality, 0x100000)

	t.Run("plain TCP selects confidentiality", func(t *testing.T) {
		session, err := NewSession("127.0.0.1", 389, nil, false, true)
		if err != nil {
			t.Fatal(err)
		}
		response, _, _, err := selectSASLLayer(offer, session.gssapiLayer, "")
		if err != nil {
			t.Fatal(err)
		}
		if response[0] != saslLayerConfidentiality {
			t.Fatalf("requested SASL layer %#02x, want confidentiality %#02x", response[0], saslLayerConfidentiality)
		}
		if _, _, _, err := selectSASLLayer(serverOffer(saslLayerNone, 0), session.gssapiLayer, ""); err == nil {
			t.Fatal("accepted a peer that only offered an unprotected connection")
		}
	})

	t.Run("TLS provides protection by default", func(t *testing.T) {
		session, err := NewSession("127.0.0.1", 636, nil, true, true)
		if err != nil {
			t.Fatal(err)
		}
		response, _, _, err := selectSASLLayer(offer, session.gssapiLayer, "")
		if err != nil {
			t.Fatal(err)
		}
		if response[0] != saslLayerNone {
			t.Fatalf("requested SASL layer %#02x, want TLS-only protection %#02x", response[0], saslLayerNone)
		}
	})
}
