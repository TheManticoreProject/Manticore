package kerberos

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestCustomKDCResolverUsesAbsoluteNames(t *testing.T) {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("test DNS server is unavailable")
		},
	}
	const realm = "example.test"
	client := NewClient("alice", realm, "").WithResolver(resolver)

	t.Run("SRV discovery", func(t *testing.T) {
		_, err := client.lookupKerberosSRV("tcp", realm)
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || dnsErr.Name != "_kerberos._tcp.example.test." {
			t.Fatalf("expected an absolute SRV lookup, got %v", err)
		}
	})

	t.Run("KDC address", func(t *testing.T) {
		_, err := resolveKDCAddrs(resolver, "kdc.example.test")
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || dnsErr.Name != "kdc.example.test." {
			t.Fatalf("expected an absolute KDC address lookup, got %v", err)
		}
	})
}
