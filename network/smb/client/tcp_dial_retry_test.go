package client

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb"
	smb2dialects "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
)

func TestStrictOrderReturnsFirstTCPDialError(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		preferred []smb.SMBProtocolVersion
		first     string
	}{
		{name: "SMB2 first", first: "SMB2"},
		{name: "SMB1 first", preferred: []smb.SMBProtocolVersion{smb.SMB_VERSION_1_0, smb.SMB_VERSION_2_0_2}, first: "SMB1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Dial("127.0.0.1", port, Options{Preferred: tc.preferred, DialTimeout: time.Second})
			if c != nil {
				defer c.Disconnect()
			}
			if err == nil || !strings.Contains(err.Error(), tc.first+" connect/negotiate failed") {
				t.Fatalf("expected the %s engine's dial error, got %v", tc.first, err)
			}
			var dialErr *net.OpError
			if !errors.As(err, &dialErr) || dialErr.Op != "dial" {
				t.Fatalf("expected a wrapped TCP dial error, got %v", err)
			}
		})
	}
}

func TestStrictOrderFallsBackAfterNegotiateFailure(t *testing.T) {
	port := startSMB2Server(t, []smb2dialects.Dialect{smb2dialects.SMB2_DIALECT_2_0_2})
	c, err := Dial("127.0.0.1", port, Options{
		Preferred:   []smb.SMBProtocolVersion{smb.SMB_VERSION_1_0, smb.SMB_VERSION_2_0_2},
		DialTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("SMB2 negotiation should succeed after the peer refuses SMB1: %v", err)
	}
	defer c.Disconnect()
	if c.Dialect() != smb.SMB_VERSION_2_0_2 {
		t.Fatalf("negotiated %s, want SMB 2.0.2", c.Dialect())
	}
}
