package client

import (
	"errors"
	"testing"

	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
)

type kerberosClientBackend struct {
	Backend
	kc    *kerberos.KerberosClient
	spn   string
	calls int
	err   error
}

func (b *kerberosClientBackend) LoginKerberos(kc *kerberos.KerberosClient, spn string) error {
	b.kc, b.spn = kc, spn
	b.calls++
	return b.err
}

func TestSMBFacadeAcceptsCallerKerberosClient(t *testing.T) {
	backendErr := errors.New("test backend stopped login")
	backend := &kerberosClientBackend{err: backendErr}
	client := &Client{backend: backend, host: "files.example.test"}
	login, ok := any(client).(interface {
		LoginKerberosWithClient(*kerberos.KerberosClient, string) error
	})
	if !ok {
		t.Fatal("the SMB facade cannot use a caller-owned Kerberos client")
	}
	shared := kerberos.NewClient("alice", "EXAMPLE.TEST", "kdc.example.test")
	if err := login.LoginKerberosWithClient(nil, ""); err == nil || backend.calls != 0 {
		t.Fatalf("nil Kerberos client reached the backend or succeeded: %v", err)
	}
	for _, tc := range []struct{ spn, want string }{
		{"", "cifs/files.example.test"},
		{"cifs/alias.example.test", "cifs/alias.example.test"},
	} {
		if err := login.LoginKerberosWithClient(shared, tc.spn); !errors.Is(err, backendErr) {
			t.Errorf("the backend error was lost: %v", err)
		}
		if backend.kc != shared || backend.spn != tc.want {
			t.Errorf("backend got the supplied client: %v, SPN %q, want %q", backend.kc == shared, backend.spn, tc.want)
		}
	}
}
