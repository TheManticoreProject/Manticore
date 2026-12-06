package ldap

import (
	"bytes"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/credcache/ccache"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

type callerKerberosSetter interface {
	SetKerberosClient(*kerberos.KerberosClient) error
}

func TestLDAPSessionPreservesCallerKerberosClientOnBindFailure(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		hasTGT          bool
	}{
		{"acquires a TGT", "error initializing Kerberos", false},
		{"preserves a TGT", "error binding with Kerberos", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCallerKerberosBindFailure(t, tc.hasTGT, tc.wantError)
		})
	}
}

func checkCallerKerberosBindFailure(t *testing.T, hasTGT bool, wantError string) {
	t.Helper()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port

	session, err := NewSession("127.0.0.1", port, nil, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	setter, ok := any(session).(callerKerberosSetter)
	if !ok {
		t.Fatal("LDAP sessions cannot use a caller-owned Kerberos client")
	}
	if err := setter.SetKerberosClient(nil); err == nil {
		t.Error("nil Kerberos client was accepted")
	}

	// The same listener accepts LDAP's initial TCP connection and then the test
	// client's KDC request. Closing the second connection forces a GSS bind error.
	kdcAttempted := make(chan struct{})
	go func() {
		ldapConn, err := listener.Accept()
		if err != nil {
			return
		}
		defer ldapConn.Close()
		kdcConn, err := listener.Accept()
		if err != nil {
			return
		}
		_ = kdcConn.Close()
		close(kdcAttempted)
	}()

	var shared *kerberos.KerberosClient
	if hasTGT {
		shared = fixtureKerberosClient(t, listener.Addr().String())
	} else {
		shared = kerberos.NewClient("alice", "EXAMPLE.TEST", listener.Addr().String()).WithTimeout(time.Second).WithPassword("unit-test-password")
		t.Cleanup(shared.Destroy)
	}
	nonKerberos, err := NewSession("127.0.0.1", port, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := any(nonKerberos).(callerKerberosSetter).SetKerberosClient(shared); err == nil {
		t.Error("a non-Kerberos LDAP session accepted a shared Kerberos client")
	}
	if err := setter.SetKerberosClient(shared); err != nil {
		t.Fatal(err)
	}
	session.SetKerberosSPNHostname("ldap.example.test")
	if connected, err := session.Connect(); connected || err == nil || !strings.Contains(err.Error(), wantError) {
		t.Fatalf("expected the supplied client's KDC to fail with %q, got %v, %v", wantError, connected, err)
	}
	select {
	case <-kdcAttempted:
	case <-time.After(time.Second):
		t.Fatal("the supplied client's KDC was not contacted")
	}
	if shared.HasTGT() != hasTGT {
		t.Fatal("the failed LDAP bind changed the caller's TGT state")
	}
	session.Close()
	if shared.HasTGT() != hasTGT {
		t.Fatal("closing LDAP changed the caller's TGT state")
	}
}

func TestLDAPClearsItsOwnKerberosClient(t *testing.T) {
	fixture := fixtureKerberosClient(t, "127.0.0.1")
	cache, err := fixture.ExportTGTCCache()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "credentials.ccache")
	if err := cache.Save(path); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials(fixture.Realm(), fixture.Username(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := creds.SetCCache(path); err != nil {
		t.Fatal(err)
	}
	client, err := newNativeGSSAPIClient("127.0.0.1", fixture.Realm(), creds)
	if err != nil || !client.kc.HasTGT() {
		t.Fatalf("LDAP-owned client did not load a TGT: %v", err)
	}
	if err := client.DeleteSecContext(); err != nil {
		t.Fatal(err)
	}
	if client.kc.HasTGT() {
		t.Fatal("LDAP cleanup left its own client's TGT available")
	}
	if !fixture.HasTGT() {
		t.Fatal("LDAP cleanup changed the original fixture client")
	}
}

func fixtureKerberosClient(t *testing.T, kdc string) *kerberos.KerberosClient {
	t.Helper()
	const realm = "EXAMPLE.TEST"
	const etype = messages.ETypeAES256CTSHMACSHA196
	principal := ccache.Principal{NameType: messages.NameTypePrincipal, Realm: realm, Components: []string{"alice"}}
	tgtName := ccache.Principal{NameType: messages.NameTypeSRVInst, Realm: realm, Components: []string{"krbtgt", realm}}
	tgt := messages.Ticket{
		TktVno: messages.KerberosV5, Realm: realm,
		SName:   messages.PrincipalName{NameType: messages.NameTypeSRVInst, NameString: tgtName.Components},
		EncPart: messages.EncryptedData{EType: etype, Cipher: []byte("opaque KDC fixture ticket")},
	}
	raw, err := tgt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	client := kerberos.NewClient("alice", realm, kdc).WithTimeout(time.Second)
	t.Cleanup(client.Destroy)
	if err := client.LoadTGTFromCCache(&ccache.CCache{
		DefaultPrincipal: principal,
		Credentials: []ccache.Credential{{
			Client: principal, Server: tgtName, Ticket: raw,
			Key: ccache.Keyblock{EType: etype, KeyValue: bytes.Repeat([]byte{0x42}, 32)},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return client
}
