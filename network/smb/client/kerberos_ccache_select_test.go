package client

import (
	"path/filepath"
	"testing"
	"time"

	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/credcache/ccache"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

// ccacheTestCred builds a ccache credential for alice@CORP.LOCAL whose server
// principal is comps.
func ccacheTestCred(t *testing.T, comps ...string) ccache.Credential {
	t.Helper()
	tkt := messages.Ticket{
		TktVno:  5,
		Realm:   "CORP.LOCAL",
		SName:   messages.PrincipalName{NameType: 2, NameString: comps},
		EncPart: messages.EncryptedData{EType: 18, Cipher: []byte{1, 2, 3}},
	}
	raw, err := tkt.Marshal()
	if err != nil {
		t.Fatalf("Ticket.Marshal: %v", err)
	}
	now := uint32(time.Now().Unix())
	return ccache.Credential{
		Client:    ccache.Principal{NameType: 1, Realm: "CORP.LOCAL", Components: []string{"alice"}},
		Server:    ccache.Principal{NameType: 2, Realm: "CORP.LOCAL", Components: comps},
		Key:       ccache.Keyblock{EType: 18, KeyValue: make([]byte, 32)},
		AuthTime:  now,
		StartTime: now,
		EndTime:   now + 3600,
		Ticket:    raw,
	}
}

func writeTestCCache(t *testing.T, creds ...ccache.Credential) string {
	t.Helper()
	cc := &ccache.CCache{
		DefaultPrincipal: ccache.Principal{NameType: 1, Realm: "CORP.LOCAL", Components: []string{"alice"}},
		Credentials:      creds,
	}
	path := filepath.Join(t.TempDir(), "krb5cc")
	if err := cc.Save(path); err != nil {
		t.Fatalf("ccache.Save: %v", err)
	}
	return path
}

// TestLoadCCacheSelection checks which ccache credential pass-the-ticket uses:
// a service ticket for the requested SPN first, then the TGT, and the first
// service ticket (under its own SPN) only when the ccache holds no TGT.
func TestLoadCCacheSelection(t *testing.T) {
	const reqSPN = "cifs/target.corp.local"
	expired := ccacheTestCred(t, "cifs", "target.corp.local")
	expired.EndTime = uint32(time.Now().Add(-time.Hour).Unix())
	noEnd := ccacheTestCred(t, "cifs", "target.corp.local")
	noEnd.EndTime = 0
	cases := []struct {
		name      string
		creds     []ccache.Credential
		reqSPN    string // defaults to reqSPN
		wantSPN   string
		wantTGT   bool
		preloaded string // SPN GetTGS must answer without a KDC, "" for none
	}{
		{
			name:    "other service ticket before TGT uses the TGT",
			creds:   []ccache.Credential{ccacheTestCred(t, "cifs", "other.corp.local"), ccacheTestCred(t, "krbtgt", "CORP.LOCAL")},
			wantSPN: reqSPN,
			wantTGT: true,
		},
		{
			name:      "ticket for the requested SPN is presented directly",
			creds:     []ccache.Credential{ccacheTestCred(t, "krbtgt", "CORP.LOCAL"), ccacheTestCred(t, "CIFS", "TARGET.corp.local")},
			wantSPN:   "CIFS/TARGET.corp.local",
			preloaded: reqSPN,
		},
		{
			name:      "bare service SPN presents the ticket under its full SPN",
			creds:     []ccache.Credential{ccacheTestCred(t, "krbtgt", "CORP.LOCAL"), ccacheTestCred(t, "cifs", "target.corp.local")},
			reqSPN:    "cifs",
			wantSPN:   "cifs/target.corp.local",
			preloaded: "cifs/target.corp.local",
		},
		{
			name:      "ticket with no end time is not treated as expired",
			creds:     []ccache.Credential{noEnd, ccacheTestCred(t, "krbtgt", "CORP.LOCAL")},
			preloaded: reqSPN,
		},
		{
			name:    "expired ticket for the requested SPN falls back to the TGT",
			creds:   []ccache.Credential{expired, ccacheTestCred(t, "krbtgt", "CORP.LOCAL")},
			wantSPN: reqSPN,
			wantTGT: true,
		},
		{
			name:      "lone service ticket is presented under its own SPN",
			creds:     []ccache.Credential{ccacheTestCred(t, "cifs", "target")},
			wantSPN:   "cifs/target",
			preloaded: "cifs/target",
		},
		{
			name:    "TGT only",
			creds:   []ccache.Credential{ccacheTestCred(t, "krbtgt", "CORP.LOCAL")},
			wantSPN: reqSPN,
			wantTGT: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := c.reqSPN
			if req == "" {
				req = reqSPN
			}
			if c.wantSPN == "" {
				c.wantSPN = req
			}
			kc := kerberos.NewClient("alice", "CORP.LOCAL", "127.0.0.1:1")
			spn, err := loadCCache(kc, writeTestCCache(t, c.creds...), req)
			if err != nil {
				t.Fatalf("loadCCache: %v", err)
			}
			if spn != c.wantSPN {
				t.Errorf("spn = %q, want %q", spn, c.wantSPN)
			}
			if kc.HasTGT() != c.wantTGT {
				t.Errorf("HasTGT = %v, want %v", kc.HasTGT(), c.wantTGT)
			}
			if c.preloaded != "" {
				if _, _, _, _, err := kc.GetTGS(c.preloaded, true); err != nil {
					t.Errorf("GetTGS(%q) did not use the preloaded ticket: %v", c.preloaded, err)
				}
			}
		})
	}
}
