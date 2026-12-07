package client

import (
	"path/filepath"
	"strings"
	"testing"

	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func passwordCreds(t *testing.T, domain string) *credentials.Credentials {
	t.Helper()
	creds, err := credentials.NewCredentials(domain, "alice", "Password1!", "")
	if err != nil {
		t.Fatalf("NewCredentials: %v", err)
	}
	return creds
}

// TestLoginKerberosSPN checks the target principal handed to the backend: the
// one given, or "cifs/<host>" built from the name Dial was given.
func TestLoginKerberosSPN(t *testing.T) {
	rb := &recordingBackend{}
	c := &Client{backend: rb, host: "fs01.corp.local"}

	if err := c.LoginKerberos(passwordCreds(t, "corp.local"), KerberosOptions{KDCHost: "dc01.corp.local"}); err != nil {
		t.Fatalf("LoginKerberos: %v", err)
	}
	if err := c.LoginKerberos(passwordCreds(t, "corp.local"), KerberosOptions{KDCHost: "dc01.corp.local", SPN: "cifs/alias.corp.local"}); err != nil {
		t.Fatalf("LoginKerberos: %v", err)
	}
	want := []string{"cifs/fs01.corp.local", "cifs/alias.corp.local"}
	if len(rb.args) != 2 || rb.args[0] != want[0] || rb.args[1] != want[1] {
		t.Errorf("SPNs = %v, want %v", rb.args, want)
	}
}

// TestNewKerberosClientIdentity checks that the realm is the upper-cased domain,
// as the KDC spells it, and that the username and KDC are carried over.
func TestNewKerberosClientIdentity(t *testing.T) {
	kc, _, err := newKerberosClient(passwordCreds(t, "corp.local"), "dc01.corp.local:88", "cifs/dc01.corp.local")
	if err != nil {
		t.Fatalf("newKerberosClient: %v", err)
	}
	if kc.Realm() != "CORP.LOCAL" || kc.Username() != "alice" || kc.KDCHost() != "dc01.corp.local:88" {
		t.Errorf("client = %s@%s via %s, want alice@CORP.LOCAL via dc01.corp.local:88", kc.Username(), kc.Realm(), kc.KDCHost())
	}
}

func TestNewKerberosClientSecrets(t *testing.T) {
	t.Setenv("KRB5CCNAME", "")

	// No secret and no KRB5CCNAME.
	creds, _ := credentials.NewCredentials("corp.local", "alice", "", "")
	if _, _, err := newKerberosClient(creds, "", "cifs/host"); err == nil || !strings.Contains(err.Error(), "no secret") {
		t.Errorf("no secret: err = %v, want a 'no secret' error", err)
	}

	// KRB5CCNAME naming a missing cache.
	t.Setenv("KRB5CCNAME", "FILE:"+filepath.Join(t.TempDir(), "missing.ccache"))
	if _, _, err := newKerberosClient(creds, "", "cifs/host"); err == nil || !strings.Contains(err.Error(), "KRB5CCNAME") {
		t.Errorf("missing KRB5CCNAME cache: err = %v, want a KRB5CCNAME error", err)
	}

	// A malformed AES key is reported, not silently ignored.
	creds, _ = credentials.NewCredentials("corp.local", "alice", "", "")
	creds.AESKey = "not-hex"
	if _, _, err := newKerberosClient(creds, "", "cifs/host"); err == nil || !strings.Contains(err.Error(), "AES key") {
		t.Errorf("bad AES key: err = %v, want an AES key error", err)
	}

	// An NT hash selects overpass-the-hash.
	creds, _ = credentials.NewCredentials("corp.local", "alice", "", ":8846f7eaee8fb117ad06bdd830b7586c")
	if _, _, err := newKerberosClient(creds, "", "cifs/host"); err != nil {
		t.Errorf("NT hash: %v", err)
	}
}

// TestSMB1LoginKerberosNilClient checks that the SMB1 backend, which now
// supports Kerberos, refuses a login without a Kerberos client.
func TestSMB1LoginKerberosNilClient(t *testing.T) {
	err := (&smb1Backend{engine: &smb1.Client{}}).LoginKerberos(nil, "cifs/host")
	if err == nil || !strings.Contains(err.Error(), "Kerberos client") {
		t.Errorf("LoginKerberos(nil) = %v, want the missing-client error", err)
	}
}

// TestCCacheServiceSPN covers the ccache service-ticket detection that lets a
// ready service ticket (getST/pyGPOAbuse) be presented without a TGT.
func TestCCacheServiceSPN(t *testing.T) {
	sp := func(parts ...string) *kerberos.ServiceTicket {
		return &kerberos.ServiceTicket{SName: messages.PrincipalName{NameString: parts}}
	}
	cases := []struct {
		name    string
		st      *kerberos.ServiceTicket
		wantSPN string
		wantOK  bool
	}{
		{"service ticket", sp("cifs", "host.corp.local"), "cifs/host.corp.local", true},
		{"short host", sp("CIFS", "host"), "CIFS/host", true},
		{"tgt is not a service ticket", sp("krbtgt", "CORP.LOCAL"), "", false},
		{"malformed single component", sp("cifs"), "", false},
		{"nil", nil, "", false},
	}
	for _, c := range cases {
		spn, ok := ccacheServiceSPN(c.st)
		if ok != c.wantOK || spn != c.wantSPN {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", c.name, spn, ok, c.wantSPN, c.wantOK)
		}
	}
}
