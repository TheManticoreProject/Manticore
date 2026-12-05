package ldap

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"sync"

	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/windows/credentials"

	"github.com/go-ldap/ldap/v3"
)

// Session represents an LDAP session with configuration and connection details.
//
// Fields:
//
//	host (string): The hostname or IP address of the LDAP server.
//	port (int): The port number to connect to on the LDAP server.
//	connection (*ldap.Conn): The LDAP connection object.
//	domain (string): The domain name for the LDAP server.
//	username (string): The username for authentication.
//	password (string): The password for authentication.
//	debug (bool): A flag indicating whether to enable debug mode.
//	useldaps (bool): A flag indicating whether to use LDAPS (LDAP over SSL).
//	usekerberos (bool): A flag indicating whether to use Kerberos for authentication.
//
// Example:
//
//	session, err := NewSession("ldap.example.com", 389, credentials, false, false)
//	if err != nil {
//		log.Fatalf("Failed to create session: %s", err)
//	}
//	success, err := session.Connect()
//	if !success {
//		log.Fatalf("Failed to connect to LDAP server: %s", err)
//	}
type Session struct {
	// Network
	host       string
	port       int
	connection *ldap.Conn
	// Naming-context aliases share one lookup per connection.
	namingContextsMu sync.Mutex
	namingContexts   namingContextCache
	// Credentials
	credentials *credentials.Credentials
	// Config
	useldaps    bool
	usekerberos bool
	// tlsSkipVerify disables certificate verification for LDAPS when explicitly set.
	tlsSkipVerify bool
	// gssapiLayer is the SASL GSSAPI security layer to negotiate for Kerberos
	// binds (RFC 4752 §3.1). It defaults to no security layer (auth only); use
	// SetGSSAPISigning / SetGSSAPISealing to request integrity or confidentiality.
	gssapiLayer byte
	// spnHostname overrides the hostname used to build the ldap/<host> service
	// principal name for the Kerberos bind. It is empty by default, in which case
	// the SPN is built from host. Set it (via SetKerberosSPNHostname) when host is
	// an IP address: Active Directory registers the SPN under the DC's FQDN, so a
	// Kerberos bind by IP needs the FQDN here while the TCP connection and the KDC
	// exchanges still use host.
	spnHostname string
	// gssClient retains the GSSAPI client for the lifetime of the session so the
	// negotiated per-message security context survives past the bind and is torn
	// down on Close.
	gssClient *nativeGSSAPIClient
	// pageSize is the number of entries a paged search asks the server for per
	// page. It defaults to DefaultPageSize; use SetPageSize to change it. Zero
	// means unset and selects DefaultPageSize, so a Session built as a literal
	// rather than through NewSession still pages.
	pageSize uint32
}

// DefaultPageSize is the page size a session requests for a paged search unless
// SetPageSize says otherwise.
//
// It matches MaxPageSize in the default Active Directory query policy
// (CN=Default Query Policy,CN=Query-Policies,CN=Directory Service,CN=Windows NT,
// CN=Services,<configurationNamingContext>), which is the ceiling a domain
// controller applies to a paged search out of the box.
const DefaultPageSize uint32 = 1000

// NewSession creates a new LDAP session with the provided configuration and credentials.
// LDAPS verifies the server certificate and the connection host by default.
//
// Parameters:
//
//	host (string): The hostname or IP address of the LDAP server.
//	port (int): The port number to connect to on the LDAP server. Must be in the range 1-65535.
//	credentials (*credentials.Credentials): The credentials to use for authentication.
//	useldaps (bool): A flag indicating whether to use LDAPS (LDAP over SSL).
//	usekerberos (bool): A flag indicating whether to use Kerberos for authentication.
//
// Returns:
//
//	*Session: A new LDAP session object.
//	error: An error object if the creation fails, otherwise nil.
//
// Example:
//
//	session, err := NewSession("ldap.example.com", 389, credentials, false, false)
//	if err != nil {
//		logger.Warn(fmt.Sprintf("Error creating LDAP session: %s", err))
//		return
//	}
func NewSession(host string, port int, credentials *credentials.Credentials, useldaps bool, usekerberos bool) (*Session, error) {
	s := &Session{}

	// Check if TCP port is valid
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port number. Port must be in the range 1-65535")
	}

	// Network
	s.host = host
	s.port = port

	// Credentials
	s.credentials = credentials

	// Config
	s.useldaps = useldaps
	s.usekerberos = usekerberos
	// Preserve the historical default of an auth-only GSSAPI bind (no ongoing
	// sign/seal); callers opt into a security layer explicitly.
	s.gssapiLayer = saslLayerNone
	// Preserve the historical page size every paged search used to hardcode.
	s.pageSize = DefaultPageSize

	return s, nil
}

// NewSessionFromConn wraps an already connected and already bound go-ldap
// connection in a Session, so the high-level LDAP workflows (queries, RBCD,
// shadow credentials, ACL edits, ...) run over it regardless of how it was
// authenticated. It is the LDAP counterpart of the SMB client's NewSMB2Session:
// the attack layer takes a *Session, and this is how a caller that obtained its
// connection by some other means — an NTLM relay, a pass-the-hash or
// pass-the-ticket bind performed elsewhere, a replayed exchange, an external SSP
// — hands that connection to it without re-authenticating here.
//
// conn MUST already be connected and bound; this constructor performs no bind and
// holds no credentials (none are needed once the bind is done). Searches page at
// DefaultPageSize; change it with SetPageSize. Closing the Session closes conn.
func NewSessionFromConn(conn *ldap.Conn) *Session {
	return &Session{
		connection: conn,
		pageSize:   DefaultPageSize,
	}
}

// SetGSSAPISigning requests the RFC 4752 integrity (signing) security layer for
// Kerberos binds: after the bind, every LDAP PDU is GSS-signed and its integrity
// verified on receipt. It must be called before Connect.
func (s *Session) SetGSSAPISigning() {
	s.gssapiLayer = saslLayerIntegrity
}

// SetGSSAPISealing requests the RFC 4752 confidentiality (sealing) security layer
// for Kerberos binds: after the bind, every LDAP PDU is GSS-encrypted (which also
// implies integrity). It must be called before Connect.
func (s *Session) SetGSSAPISealing() {
	s.gssapiLayer = saslLayerConfidentiality
}

// SetTLSSkipVerify controls whether the server certificate is verified when
// establishing an LDAPS connection.
//
// Parameters:
//
//	skip (bool): When false (the default), the certificate chain and hostname are
//	             validated and the connection fails if validation does not succeed.
//	             When true, the server certificate is not verified.
//
// This must be called before Connect to take effect.
func (s *Session) SetTLSSkipVerify(skip bool) {
	s.tlsSkipVerify = skip
}

// SetPageSize sets how many entries a paged search asks the server for per page.
//
// The server caps this at its own limit (MaxPageSize in the Active Directory query
// policy, 1000 by default), so a larger value is not an error, it is simply not
// honoured. A smaller one costs more round-trips and returns the first entries
// sooner.
//
// It applies to subsequent single-level and subtree enumeration searches made
// through Query, QueryWithControls, and their scope wrappers. Base-object reads,
// including GetNtSecurityDescriptorOf, are unpaged. It may be called at any time,
// before or after Connect.
//
// Parameters:
//
//	pageSize (uint32): The number of entries per page. Zero means unset and
//	  selects DefaultPageSize.
func (s *Session) SetPageSize(pageSize uint32) {
	s.pageSize = pageSize
}

// GetPageSize returns the page size a paged search on this session requests, which
// is DefaultPageSize unless SetPageSize set another one.
func (s *Session) GetPageSize() uint32 {
	if s.pageSize == 0 {
		return DefaultPageSize
	}
	return s.pageSize
}

// SetKerberosSPNHostname sets the hostname used to build the ldap/<host> service
// principal name for a Kerberos bind, overriding the connection host.
//
// Use it when the session connects to a domain controller by IP address: Active
// Directory registers the ldap SPN under the DC's FQDN, so a Kerberos bind by IP
// fails with KDC_ERR_S_PRINCIPAL_UNKNOWN unless the SPN is built from the FQDN. The
// TCP connection and the KDC exchanges continue to use the connection host, so the
// IP is still what is dialled.
//
// Parameters:
//
//	hostname (string): The FQDN to use in the SPN, or empty to use the connection host.
func (s *Session) SetKerberosSPNHostname(hostname string) {
	s.spnHostname = hostname
}

// kerberosSPNHostname returns the hostname the ldap SPN is built from: the override
// when one was set, otherwise the connection host.
func (s *Session) kerberosSPNHostname() string {
	if s.spnHostname != "" {
		return s.spnHostname
	}
	return s.host
}

// Connect establishes a connection to the LDAP server. It supports both regular LDAP and LDAPS connections,
// and can optionally use Kerberos for authentication.
// Simple password binds require LDAPS.
//
// Returns:
//
//	bool: True if the connection is successful, false otherwise.
//
// Example:
//
//	session, err := NewSession("ldap.example.com", 389, credentials, false, false)
//	if err != nil {
//		logger.Warn(fmt.Sprintf("Error creating LDAP session: %s", err))
//		return
//	}
//	success := session.Connect()
//	if success {
//		logger.Info(fmt.Sprintf("Successfully connected to LDAP server: %s", s.host))
//	} else {
//		logger.Warn(fmt.Sprintf("Error connecting to LDAP server: %s", err))
//	}
func (s *Session) Connect() (bool, error) {
	if !s.useldaps && !s.usekerberos && s.credentials != nil &&
		!s.credentials.CanPassTheHash() && s.credentials.GetPassword() != "" {
		return false, fmt.Errorf("simple LDAP password bind requires TLS (use LDAPS or select Kerberos authentication)")
	}

	var err error

	// Dial the transport ourselves and interpose a SASL wrapper connection so a
	// negotiated GSSAPI security layer (sign/seal) can be applied to every LDAP
	// PDU after the bind. The server certificate is captured for LDAPS so a
	// tls-server-end-point channel-binding token can be sent during the bind.
	var rawConn net.Conn
	var serverCert *x509.Certificate
	if s.useldaps {
		tlsConn, derr := tls.DialWithDialer(
			&net.Dialer{Timeout: ldap.DefaultTimeout},
			"tcp",
			fmt.Sprintf("%s:%d", s.host, s.port),
			&tls.Config{InsecureSkipVerify: s.tlsSkipVerify},
		)
		if derr != nil {
			return false, fmt.Errorf("error connecting to LDAPS server: %s", derr)
		}
		if certs := tlsConn.ConnectionState().PeerCertificates; len(certs) > 0 {
			serverCert = certs[0]
		}
		rawConn = tlsConn
	} else {
		rawConn, err = net.DialTimeout("tcp", fmt.Sprintf("%s:%d", s.host, s.port), ldap.DefaultTimeout)
		if err != nil {
			return false, fmt.Errorf("error connecting to LDAP server: %s", err)
		}
	}

	sc := newSASLConn(rawConn)
	ldapConnection := ldap.NewConn(sc, s.useldaps)
	ldapConnection.Start()

	// Use Kerberos
	if s.usekerberos {
		// Native (stdlib-only) GSSAPI SASL bind; the DC is both the LDAP server
		// and the KDC. Realm is the credentials' domain, upper-cased by
		// newNativeGSSAPIClient.
		// The SPN is built from the DC's FQDN when host is an IP (see spnHostname).
		servicePrincipalName := fmt.Sprintf("ldap/%s", s.kerberosSPNHostname())
		gssClient, gerr := newNativeGSSAPIClient(s.host, s.credentials.GetDomain(), s.credentials)
		if gerr != nil {
			ldapConnection.Close()
			return false, fmt.Errorf("error initializing Kerberos: %w", gerr)
		}
		gssClient.desiredLayer = s.gssapiLayer
		// Over LDAPS, bind the GSSAPI context to the TLS channel (RFC 5929
		// tls-server-end-point), which AD requires when channel binding is enforced.
		if serverCert != nil {
			gssClient.channelBindings = gssapi.GSSChannelBindings(tlsServerEndPointCBT(serverCert))
		}
		s.gssClient = gssClient

		err = ldapConnection.GSSAPIBindRequest(
			gssClient,
			&ldap.GSSAPIBindRequest{
				ServicePrincipalName: servicePrincipalName,
				AuthZID:              "",
			},
		)
		if err != nil {
			ldapConnection.Close()
			return false, fmt.Errorf("error binding with Kerberos: %w", err)
		}

		// Install the negotiated security layer on the connection so subsequent
		// PDUs are signed and/or sealed. A no-security-layer bind leaves the
		// connection as a transparent pass-through.
		if cipher := gssClient.securityLayer(); cipher != nil {
			sc.activate(cipher)
		}
	} else {
		if s.credentials.CanPassTheHash() {
			// Bind with Pass the NT Hash using an NTLMSSP bind keyed on the NT hash,
			// not a cleartext simple bind keyed on the password. The native NTLM
			// client asserts the ldap/ SPN and, over LDAPS, binds the
			// authentication to the TLS channel (RFC 5929 tls-server-end-point),
			// which a DC enforcing LDAP channel binding requires.
			negotiator := &nativeNTLMNegotiator{
				domain:  s.credentials.GetDomain(),
				spnHost: s.kerberosSPNHostname(),
			}
			if serverCert != nil {
				negotiator.channelBindings = tlsServerEndPointCBT(serverCert)
			}
			_, err = ldapConnection.NTLMChallengeBind(&ldap.NTLMBindRequest{
				Domain:     s.credentials.GetDomain(),
				Username:   s.credentials.GetUsername(),
				Hash:       s.credentials.GetNTHash(),
				Negotiator: negotiator,
			})
			if err != nil {
				ldapConnection.Close()
				return false, fmt.Errorf("error binding with Pass the NT Hash: %w", err)
			}
		} else if len(s.credentials.GetPassword()) > 0 {
			// Bind with a password over the TLS-protected connection.
			err = ldapConnection.Bind(fmt.Sprintf("%s@%s", s.credentials.GetUsername(), s.credentials.GetDomain()), s.credentials.GetPassword())
			if err != nil {
				ldapConnection.Close()
				return false, fmt.Errorf("error binding with credentials: %w", err)
			}
		} else {
			// Bind anonymously when no authentication secret is available. A
			// non-empty name with an empty password is a distinct unauthenticated
			// bind shape and leaks the caller-supplied username on the wire.
			err = ldapConnection.UnauthenticatedBind("")
			if err != nil {
				ldapConnection.Close()
				return false, fmt.Errorf("error binding anonymously: %w", err)
			}
		}
	}

	s.connection = ldapConnection

	return true, nil
}

// ReConnect attempts to re-establish the LDAP connection by closing the current connection and calling the Connect method again.
//
// Returns:
//
//	bool: True if the reconnection is successful, false otherwise.
//
// Example:
//
//	session := &Session{}
//	success := session.ReConnect()
//	if success {
//		fmt.Println("Reconnected successfully")
//	} else {
//		fmt.Println("Failed to reconnect")
//	}
//
// Note:
//
//	This function assumes that the Session struct has a valid connection object and that the Connect method is implemented correctly.
func (s *Session) ReConnect() (bool, error) {
	s.closeConnection()
	return s.Connect()
}

// closeConnection gracefully terminates an established LDAP session. RFC 4511
// defines UnbindRequest as the protocol-level quit operation; if it cannot be
// sent, Close still guarantees that the underlying connection is released.
func (s *Session) closeConnection() {
	if s.connection == nil {
		return
	}

	connection := s.connection
	if err := connection.Unbind(); err != nil {
		_ = connection.Close()
	}
}

// Close terminates the LDAP session by closing the current connection.
//
// Example:
//
//	session := &Session{}
//	session.Close()
//
// Note:
//
//	This function assumes that the Session struct has a valid connection object.
func (s *Session) Close() {
	s.closeConnection()
	if s.gssClient != nil {
		s.gssClient.DeleteSecContext()
		s.gssClient = nil
	}
}
