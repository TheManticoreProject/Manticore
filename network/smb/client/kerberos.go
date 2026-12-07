package client

import (
	"fmt"
	"os"
	"strings"

	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/credcache/keytab"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

// KerberosOptions configures LoginKerberos.
type KerberosOptions struct {
	// KDCHost is the address of the KDC (a domain controller). When empty, the
	// KDC is discovered through the DNS SRV records of the realm.
	KDCHost string
	// SPN is the service principal name of the server. When empty it defaults
	// to "cifs/<host>", where host is the name Dial was given; dial by DNS name,
	// not by IP address, for the default to name a registered principal.
	SPN string
}

// LoginKerberos authenticates a session with Kerberos over SPNEGO. The realm is
// creds' domain, upper-cased, and the client principal its username. The first secret creds
// holds, in this order, obtains the credentials:
//
//   - a ccache (creds.CCache) or a .kirbi (creds.Kirbi): pass-the-ticket, the
//     realm and username are taken from the ticket;
//   - a keytab (creds.Keytab) or an AES key (creds.AESKey): pass-the-key;
//   - an NT hash: overpass-the-hash (RC4);
//   - a password.
//
// When creds holds none of them, the TGT is loaded from the ccache named by the
// KRB5CCNAME environment variable.
//
// Kerberos is supported over SMB1 and SMB 2.0.2 and later.
func (c *Client) LoginKerberos(creds *credentials.Credentials, opts KerberosOptions) error {
	if creds == nil {
		return fmt.Errorf("kerberos login requires credentials but none were provided")
	}
	spn := opts.SPN
	if spn == "" {
		spn = "cifs/" + c.host
	}
	kc, spn, err := newKerberosClient(creds, opts.KDCHost, spn)
	if err != nil {
		return err
	}
	return c.LoginKerberosWithClient(kc, spn)
}

// LoginKerberosWithClient authenticates an SMB session with a caller-owned
// Kerberos client. A caller can use the same client across sequential logins
// while each SMB session establishes its own security context. If spn is empty,
// the target is cifs/<host> using the name passed to Dial. The caller manages
// the lifetime of the Kerberos client.
func (c *Client) LoginKerberosWithClient(kc *kerberos.KerberosClient, spn string) error {
	if kc == nil {
		return fmt.Errorf("kerberos login requires a Kerberos client")
	}
	if spn == "" {
		spn = "cifs/" + c.host
	}
	return c.backend.LoginKerberos(kc, spn)
}

// newKerberosClient builds the native Kerberos client LoginKerberos
// authenticates with, from the first secret creds holds. reqSPN is the service
// principal the caller intends to target; the returned SPN is normally reqSPN,
// but when a ccache supplies a ready service ticket (see loadCCache) it is that
// ticket's own SPN, so the SPNEGO exchange presents the ticket verbatim.
func newKerberosClient(creds *credentials.Credentials, kdcHost, reqSPN string) (*kerberos.KerberosClient, string, error) {
	// The domain of SMB credentials is a Windows domain name, which is
	// case-insensitive; its Kerberos realm is the upper-case DNS domain name
	// (as impacket and the Windows client form it), and the KDC replies with
	// that spelling.
	kc := kerberos.NewClient(creds.GetUsername(), strings.ToUpper(creds.GetDomain()), kdcHost)

	switch {
	case creds.GetCCache() != "":
		spn, err := loadCCache(kc, creds.GetCCache(), reqSPN)
		if err != nil {
			return nil, "", err
		}
		return kc, spn, nil
	case creds.GetKirbi() != "":
		if err := kc.LoadTGTFromKirbiFile(creds.GetKirbi()); err != nil {
			return nil, "", fmt.Errorf("kerberos: cannot load the TGT from %q: %w", creds.GetKirbi(), err)
		}
	case creds.GetKeytab() != "":
		kt, err := keytab.Load(creds.GetKeytab())
		if err != nil {
			return nil, "", fmt.Errorf("kerberos: cannot read keytab %q: %w", creds.GetKeytab(), err)
		}
		if err := kc.WithKeytab(kt, 0); err != nil {
			return nil, "", err
		}
	case creds.GetAESKey() != "":
		if err := kc.WithAESKey(creds.GetAESKey()); err != nil {
			return nil, "", fmt.Errorf("kerberos: invalid AES key: %w", err)
		}
	case creds.GetNTHash() != "":
		if err := kc.WithNTHash(creds.GetNTHash()); err != nil {
			return nil, "", fmt.Errorf("kerberos: invalid NT hash: %w", err)
		}
	case creds.GetPassword() != "":
		kc.WithPassword(creds.GetPassword())
	default:
		if os.Getenv("KRB5CCNAME") == "" {
			return nil, "", fmt.Errorf("kerberos: no secret to authenticate with: provide a password, NT hash, AES key, keytab, ccache or kirbi, or set KRB5CCNAME")
		}
		if err := kc.LoadTGTFromCCacheEnv(); err != nil {
			return nil, "", fmt.Errorf("kerberos: cannot load the TGT from KRB5CCNAME: %w", err)
		}
	}
	return kc, reqSPN, nil
}

// loadCCache wires a ccache into kc for pass-the-ticket and returns the SPN the
// SPNEGO exchange should target. A ccache may hold a ready service ticket
// (e.g. produced by getST/pyGPOAbuse) instead of a TGT; when so, that ticket is
// used directly (no TGT, no KDC round-trip, like impacket) and its own SPN is
// returned so the preloaded ticket is the one presented. Otherwise the TGT is
// loaded and reqSPN is kept (the service ticket is then obtained via GetTGS).
func loadCCache(kc *kerberos.KerberosClient, path, reqSPN string) (string, error) {
	// serviceTicketFromCCache with spn "" returns the first real (non-config)
	// credential; use it directly when it is a service ticket rather than a TGT.
	if st, err := kerberos.LoadServiceTicketFromCCacheFile(path, ""); err == nil {
		if spn, ok := ccacheServiceSPN(st); ok {
			if err := kc.LoadServiceTicket(st); err != nil {
				return "", fmt.Errorf("kerberos: cannot load the service ticket from ccache %q: %w", path, err)
			}
			return spn, nil
		}
	}
	if err := kc.LoadTGTFromCCacheFile(path); err != nil {
		return "", fmt.Errorf("kerberos: cannot load the TGT from ccache %q: %w", path, err)
	}
	return reqSPN, nil
}

// ccacheServiceSPN reports whether st is a usable service ticket (a well-formed
// service principal that is not a krbtgt TGT) and, if so, its "service/host" SPN.
func ccacheServiceSPN(st *kerberos.ServiceTicket) (string, bool) {
	if st == nil || len(st.SName.NameString) < 2 || strings.EqualFold(st.SName.NameString[0], "krbtgt") {
		return "", false
	}
	return st.SName.NameString[0] + "/" + st.SName.NameString[1], true
}
