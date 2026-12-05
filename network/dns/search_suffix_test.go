package dns_test

import (
	"errors"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dns"
)

func TestExplicitDNSLookupUsesAbsoluteName(t *testing.T) {
	server := serveDNS(t)
	for _, name := range []string{"missing.test", "missing.test."} {
		t.Run(name, func(t *testing.T) {
			_, err := dns.DNSLookupWithError(name, server)
			var dnsErr *net.DNSError
			if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
				t.Fatalf("expected NXDOMAIN, got %v", err)
			}
			// The resolver reports the original name before any search-list
			// processing. An absolute input bypasses that processing entirely.
			if dnsErr.Name != "missing.test." {
				t.Fatalf("explicit DNS lookup used %q, want absolute name missing.test.", dnsErr.Name)
			}
		})
	}
}
