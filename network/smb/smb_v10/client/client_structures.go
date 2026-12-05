package client

import (
	"github.com/TheManticoreProject/Manticore/network/smb/fingerprint"
	"net"
	"sync/atomic"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/securitymode"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/guid"
)

var (
	// DefaultNativeOS and DefaultNativeLanMan are the informational strings sent
	// in SESSION_SETUP_ANDX when the caller leaves Client.NativeOS /
	// Client.NativeLanMan empty. They must be non-empty: strict servers reject a
	// session setup whose native strings are blank.
	//
	// They come from the fingerprint profile rather than being literals here,
	// because they reach the wire and describe the sender. They previously read
	// "Unix" and "Samba", which named a different implementation than this one.
	DefaultNativeOS     = fingerprint.Default().NativeOS
	DefaultNativeLanMan = fingerprint.Default().NativeLanMan
)

const (
	// DefaultMaxBufferSize is the client's own maximum receive buffer, declared in
	// SESSION_SETUP_ANDX when Client.MaxBufferSize is left zero.
	//
	// [MS-CIFS] 2.2.4.53.1 defines this field as the largest message the *client* can
	// receive, so it is a property of the client and not an echo of what the server
	// advertised: the field is 16 bits wide, while the server's MaxBufferSize is 32
	// bits and routinely exceeds it. 16644 is the value Windows sends, and the value
	// this repository's own SMB1 server defaults to.
	DefaultMaxBufferSize uint16 = 16644

	// DefaultMaxMpxCount is the maximum number of outstanding SMB1 requests this
	// client reports in SESSION_SETUP_ANDX. The value is client-owned and is capped
	// by the server's negotiated MaxMpxCount before it reaches the wire.
	DefaultMaxMpxCount uint16 = 50
)

// Client represents an SMB v1.0 client
type Client struct {
	// Transport is the transport layer for the client
	Transport transport.Transport

	// Session is the session for the client
	Session *Session

	// Connection is the connection for the client
	Connection *Connection

	// NativeOS is the native operating system of the client
	NativeOS string

	// NativeLanMan is the native LAN Manager of the client
	NativeLanMan string

	// Workstation is the workstation name of the client
	Workstation string

	// MaxBufferSize is the largest message this client can receive, declared in
	// SESSION_SETUP_ANDX. Zero selects DefaultMaxBufferSize.
	MaxBufferSize uint16
}

// Connection represents an established SMB connection between the client and server
type Connection struct {
	Server *Server

	// ServerName is the caller-supplied hostname for tree-connect UNC paths.
	// When empty, those paths use Server.Host.
	ServerName string

	// ClientNextSendSequenceNumber is the sequence number for the next signed request being sent
	ClientNextSendSequenceNumber uint32

	// ClientResponseSequenceNumber is the expected sequence numbers for responses of outstanding signed requests, indexed by PID and MID
	ClientResponseSequenceNumber map[uint32]uint32

	// ConnectionlessSessionID is the SMB Connection identifier for connectionless transport
	ConnectionlessSessionID uint32

	// IsSigningActive indicates whether message signing is active
	IsSigningActive bool

	// NegotiateSent indicates whether an SMB_COM_NEGOTIATE request has been sent
	NegotiateSent bool

	// NTLMChallenge is the cryptographic challenge received from the server during negotiation
	NTLMChallenge []byte

	// OpenTable is the list of Opens, allowing lookups based on FID
	OpenTable map[uint16]interface{}

	// PIDMIDList is the list of outstanding SMB commands
	PIDMIDList []interface{}

	// messageIDCounter hands out the MID of each request sent on this
	// connection, via nextMID. Its zero value is usable, so a Connection built
	// as a struct literal needs no initialisation.
	messageIDCounter atomic.Uint32

	// SearchOpenTable is the list of SearchOpens representing open file searches
	SearchOpenTable []interface{}

	// SelectedDialect is the SMB Protocol dialect selected for this connection
	SelectedDialect string

	// MaxMpxCount is the maximum number of commands permitted to be outstanding
	MaxMpxCount uint16

	// SessionTable is the list of authenticated sessions established on this connection
	SessionTable map[uint16]*Session

	// ShareLevelAccessControl indicates whether the server requires share passwords instead of user accounts
	ShareLevelAccessControl bool

	// SigningChallengeResponse is the challenge response used for signing
	SigningChallengeResponse []byte

	// SigningSessionKey is the session key used for signing packets
	SigningSessionKey []byte

	// TreeConnectTable is the list of tree connects over this SMB connection
	TreeConnectTable map[uint16]interface{}
}

// Server represents the server for the client
type Server struct {
	// Host is the IP address of the server
	Host net.IP

	// Port is the port number of the server
	Port int

	// Name is the name of the server
	Name string

	// SecurityMode is the security mode of the server
	SecurityMode securitymode.SecurityMode

	// SigningState is the signing policy of the server (Disabled, Enabled, or Required)
	SigningState string

	// Capabilities is the capabilities of the server
	Capabilities capabilities.Capabilities

	// MaxBufferSize is the negotiated maximum size for SMB messages sent to server
	MaxBufferSize uint32

	// ChallengeResponse indicates whether server supports challenge/response authentication
	ChallengeResponse bool

	// SessionKey is the session key value returned by the server in negotiate response
	SessionKey uint32

	// SystemTime is the system time of the server
	SystemTime types.SMB_TIME

	// TimeZone is the time zone of the server
	TimeZone int16

	// DomainName is the domain name of the server
	DomainName string

	// ServerGUID is the GUID of the server
	ServerGUID guid.GUID

	// Server identity advertised in the NTLM CHALLENGE during the extended-security
	// session setup: the NetBIOS/DNS computer and domain names and the OS version.
	// Populated by SessionSetup; empty/zero before authentication.
	NetBIOSComputerName string
	NetBIOSDomainName   string
	DNSComputerName     string
	DNSDomainName       string
	OSVersionMajor      uint8
	OSVersionMinor      uint8
	OSVersionBuild      uint16

	// OSName is the server's native operating-system string from the SESSION_SETUP
	// response (NativeOS). SMB1 only; populated by SessionSetup.
	OSName string

	// SupportsNTLMv2 reports whether the server's NTLM CHALLENGE advertised
	// extended session security (NTLM2 / NTLMv2). Populated by SessionSetup.
	SupportsNTLMv2 bool
}
