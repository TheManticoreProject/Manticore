package client

import (
	"fmt"
	"net"

	"github.com/TheManticoreProject/Manticore/network/smb"
	"github.com/TheManticoreProject/Manticore/network/smb/fingerprint"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	smb2 "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

// Client is the generic, version-agnostic SMB client. It negotiates a dialect
// once and routes every operation to a version-specific backend (SMB1/SMB2/…).
// The surface is flat: the client holds the current session and tree, mirroring
// the underlying engines.
type Client struct {
	backend Backend
	host    string
	port    int
	opts    Options
}

// Dial connects to host:port, negotiates a dialect according to opts, and
// returns a ready-to-authenticate Client.
//
// Selection is driven by opts.Preferred (highest priority first; defaults to all
// supported versions, best first) and opts.Policy:
//
//   - PolicyStrictOrder (default) tries the preferred versions in order and
//     returns the first the server accepts. It reconnects after failed SMB
//     negotiation and returns immediately on a failed Direct TCP dial. It can
//     select a lower dialect even when the server supports a higher one.
//   - PolicyHighestInSet performs a single SMB1 multi-protocol negotiate and
//     uses the server's highest-supported dialect within the set.
func Dial(host string, port int, opts Options) (*Client, error) {
	ip, err := resolveHost(host)
	if err != nil {
		return nil, err
	}

	prefs := opts.Preferred
	if len(prefs) == 0 {
		prefs = defaultPreference()
	}
	if opts.Transport == TransportNetBIOS {
		// [MS-SMB2] 3.2.5.2: a client implementing SMB 3.1.1 must not complete
		// a negotiate over NetBIOS (it must reconnect over Direct TCP), so 3.1.1
		// is not offered on this transport.
		prefs = withoutVersion(prefs, smb.SMB_VERSION_3_1_1)
		if len(prefs) == 0 {
			return nil, fmt.Errorf("SMB 3.1.1 is not available over NetBIOS: no other version in the preference list for %s", host)
		}
	}

	if opts.Policy == PolicyHighestInSet {
		return dialHighestInSet(host, ip, port, opts, prefs)
	}
	return dialStrictOrder(host, ip, port, opts, prefs)
}

// dialSMB2 connects with the SMB2 engine and performs its native negotiate,
// offering exactly the SMB2 dialects in offered. The connect/negotiate exchange
// runs under the per-attempt dial timeout so a server that silently drops the
// probe fails the attempt instead of blocking; the bound is lifted once the
// dialect is established.
func dialSMB2(ip net.IP, host string, port int, opts Options, offered []dialects.Dialect) (*Client, error) {
	engine := smb2.NewFromTransport(opts.newTransport(host), ip, port)
	engine.Connection.ServerName = host
	offerDialects(engine, offered)
	if opts.Workstation != "" {
		engine.Workstation = opts.Workstation
	}
	engine.Transport.SetTimeout(opts.dialTimeout())
	if err := engine.Connect(ip, port); err != nil {
		engine.Transport.Close()
		return nil, fmt.Errorf("SMB2 connect/negotiate failed: %w", err)
	}
	engine.Transport.SetTimeout(0)
	return &Client{backend: newSMB2Backend(engine), host: host, port: port, opts: opts}, nil
}

// offerDialects restricts the SMB2 dialects the engine's NEGOTIATE offers to
// offered, which must be in ascending order. The engine's profile is cloned
// first, so the package-wide default profile is left untouched.
func offerDialects(engine *smb2.Client, offered []dialects.Dialect) {
	profile := engine.Profile.Clone()
	if profile == nil {
		profile = fingerprint.Default()
	}
	profile.Dialects = append([]dialects.Dialect(nil), offered...)
	engine.Profile = profile
}

// dialSMB1 connects with the SMB1 engine and performs its native negotiate.
// The connect/negotiate exchange runs under the per-attempt dial timeout so a
// server that silently drops the probe fails the attempt instead of blocking;
// the bound is lifted once the dialect is established.
func dialSMB1(ip net.IP, host string, port int, opts Options) (*Client, error) {
	engine := smb1.NewClientUsingTCPTransport(ip, port)
	engine.Transport = opts.newTransport(host)
	if net.ParseIP(host) == nil {
		engine.Connection.ServerName = host
	}
	// The SMB1 session setup requires the NativeOS / NativeLanMan fields to be set.
	if opts.Workstation != "" {
		engine.Workstation = opts.Workstation
	}
	engine.Transport.SetTimeout(opts.dialTimeout())
	if err := engine.Connect(ip, port); err != nil {
		engine.Transport.Close()
		return nil, fmt.Errorf("SMB1 connect/negotiate failed: %w", err)
	}
	engine.Transport.SetTimeout(0)
	return &Client{backend: newSMB1Backend(engine), host: host, port: port, opts: opts}, nil
}

// Dialect reports the negotiated protocol version.
func (c *Client) Dialect() smb.SMBProtocolVersion { return c.backend.Dialect() }

// ConnectionInfo reports the connection capabilities negotiated with the server:
// whether signing is required and the maximum read/write sizes.
func (c *Client) ConnectionInfo() ConnectionInfo { return c.backend.ConnectionInfo() }

// Login authenticates a session with the server.
func (c *Client) Login(creds *credentials.Credentials) error { return c.backend.Login(creds) }

// ServerIdentity reports the server identity (NetBIOS/DNS computer and domain
// names, OS version) advertised during NTLM authentication. Call it after Login.
func (c *Client) ServerIdentity() ServerIdentity { return c.backend.ServerIdentity() }

// TreeConnect connects to a share by name (e.g. "C$"), making it the current tree.
func (c *Client) TreeConnect(share string) error { return c.backend.TreeConnect(share) }

// OpenFile opens or creates a file on the current tree and returns a handle.
func (c *Client) OpenFile(path string, opts OpenOptions) (FileHandle, error) {
	return c.backend.OpenFile(path, opts)
}

// ReadFile reads up to n bytes from the open file starting at off.
func (c *Client) ReadFile(h FileHandle, off uint64, n uint32) ([]byte, error) {
	return c.backend.ReadFile(h, off, n)
}

// WriteFile writes data to the open file at off and returns the bytes written.
func (c *Client) WriteFile(h FileHandle, off uint64, data []byte) (uint32, error) {
	return c.backend.WriteFile(h, off, data)
}

// CloseFile closes a handle returned by OpenFile.
func (c *Client) CloseFile(h FileHandle) error { return c.backend.CloseFile(h) }

// ListDirectory enumerates entries of a directory on the current tree.
func (c *Client) ListDirectory(path, pattern string) ([]FileInfo, error) {
	return c.backend.ListDirectory(path, pattern)
}

// QuerySecurityDescriptor returns the raw self-relative SECURITY_DESCRIPTOR bytes
// for path on the current tree. info selects which parts (owner, group, DACL, SACL)
// to retrieve; parse the result with github.com/TheManticoreProject/winacl.
func (c *Client) QuerySecurityDescriptor(path string, info SecurityInformation) ([]byte, error) {
	return c.backend.QuerySecurityDescriptor(path, info)
}

// DeleteFile deletes a file on the current tree.
func (c *Client) DeleteFile(path string) error { return c.backend.DeleteFile(path) }

// CreateDirectory creates a directory on the current tree.
func (c *Client) CreateDirectory(path string) error { return c.backend.CreateDirectory(path) }

// DeleteDirectory removes an empty directory on the current tree.
func (c *Client) DeleteDirectory(path string) error { return c.backend.DeleteDirectory(path) }

// RenameFile renames (or moves) a file or directory on the current tree. It fails
// if newPath already exists.
func (c *Client) RenameFile(oldPath, newPath string) error {
	return c.backend.RenameFile(oldPath, newPath)
}

// CheckDirectory returns nil if path names an existing directory on the current
// tree, and an error otherwise.
func (c *Client) CheckDirectory(path string) error { return c.backend.CheckDirectory(path) }

// TreeDisconnect disconnects the current tree.
func (c *Client) TreeDisconnect() error { return c.backend.TreeDisconnect() }

// Logoff tears down the authenticated session.
func (c *Client) Logoff() error { return c.backend.Logoff() }

// Disconnect closes the underlying transport connection.
func (c *Client) Disconnect() error { return c.backend.Disconnect() }

// resolveHost accepts a literal IP or a hostname and returns an IP address.
func resolveHost(host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses found for host %q", host)
	}
	return ips[0], nil
}
