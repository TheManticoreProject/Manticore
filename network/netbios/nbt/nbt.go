package nbt

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TheManticoreProject/Manticore/network/netbios"
	"github.com/TheManticoreProject/Manticore/network/netbios/nbns"
)

const (
	// MaxSessionMessageLength is the payload limit of the RFC 1002 17-bit length.
	MaxSessionMessageLength = 0x1FFFF

	// DefaultCalledName is the generic NetBIOS server name that some SMB
	// servers accept in place of their configured machine name.
	DefaultCalledName = "*SMBSERVER"

	// fallbackCallingName is the CALLING name used when the local hostname
	// cannot be determined.
	//
	// It reaches the wire in a NetBIOS SESSION REQUEST (RFC 1002 4.3.2), so it
	// describes the sender to anyone reading the exchange. A generic workstation
	// name says nothing; the project name it previously carried identified the
	// implementation outright.
	//
	// This is a literal here rather than a field of the SMB fingerprint profile
	// on purpose: NetBIOS sits below SMB, and having the transport reach up into
	// an SMB package for one string would invert that.
	fallbackCallingName = "WORKSTATION"

	// NetBIOSSuffixWorkstation and NetBIOSSuffixServer are the one-byte service
	// suffixes appended to the 16th byte of a NetBIOS name: the calling name is
	// the workstation service (0x00) and the called name is the server service
	// (0x20).
	NetBIOSSuffixWorkstation byte = 0x00
	NetBIOSSuffixServer      byte = 0x20

	// maxRetargets bounds the RETARGET re-dial chain so a misbehaving server
	// cannot force an unbounded sequence of reconnects.
	maxRetargets = 5
)

// NBTTransport implements the Transport interface for NetBIOS over TCP
// Source: https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-cifs/45170055-a0cd-4910-9228-801d5bf7ac84
type NBTTransport struct {
	conn    net.Conn
	closed  atomic.Bool
	timeout time.Duration

	// handshake enables the RFC 1002 4.3 session-establishment handshake on
	// Connect; it is on by default so the port-139 path stands up a NetBIOS
	// session before the first SESSION MESSAGE.
	handshake bool
	// calledName and callingName are the CALLED and CALLING NetBIOS names sent
	// in the SESSION REQUEST.
	calledName          string
	callingName         string
	preferredCalledName string
}

// NewNBTTransport creates a new NetBIOS over TCP transport with the RFC 1002
// session-establishment handshake enabled and the CALLED name defaulting to the
// "*SMBSERVER" wildcard.
func NewNBTTransport() *NBTTransport {
	return &NBTTransport{
		handshake:   true,
		calledName:  DefaultCalledName,
		callingName: defaultCallingName(),
	}
}

// NewNBTTransportFromConn wraps an already-established connection — typically one
// returned by net.Listener.Accept — as a NetBIOS over TCP transport. Connect MUST
// NOT be called on the result; the accept-side handshake is performed by
// AcceptSession instead of by Connect.
func NewNBTTransportFromConn(conn net.Conn) *NBTTransport {
	return &NBTTransport{
		conn:        conn,
		handshake:   true,
		calledName:  DefaultCalledName,
		callingName: defaultCallingName(),
	}
}

// SetHandshakeEnabled controls whether Connect performs the RFC 1002
// session-establishment handshake. Disable it to talk to a modern server that
// accepts SESSION MESSAGEs on port 139 without a prior SESSION REQUEST.
func (n *NBTTransport) SetHandshakeEnabled(enabled bool) {
	n.handshake = enabled
}

// SetCalledName overrides the CALLED NetBIOS name sent in the SESSION REQUEST
// (defaults to "*SMBSERVER"). An empty value is ignored.
func (n *NBTTransport) SetCalledName(name string) {
	if name != "" {
		n.calledName = name
	}
}

// SetPreferredCalledName supplies a name to try before the default wildcard.
// Connect falls back to the wildcard if the peer refuses the preferred called
// name. A specific SetCalledName override takes precedence.
func (n *NBTTransport) SetPreferredCalledName(name string) {
	n.preferredCalledName = name
}

// SetCallingName overrides the CALLING NetBIOS name sent in the SESSION REQUEST
// (defaults to the local hostname). An empty value is ignored.
func (n *NBTTransport) SetCallingName(name string) {
	if name != "" {
		n.callingName = name
	}
}

// Connect establishes a NetBIOS over TCP connection and, unless the handshake
// has been disabled, performs the RFC 1002 session-establishment handshake.
func (n *NBTTransport) Connect(ipaddr net.IP, port int) error {
	// Default NetBIOS port is 139 if not specified
	if port == 0 {
		port = 139
	}

	if err := n.dial(ipaddr, port); err != nil {
		return err
	}

	if n.handshake {
		calledName, fallback := n.calledName, ""
		if calledName == DefaultCalledName && n.preferredCalledName != "" && n.preferredCalledName != calledName {
			calledName, fallback = n.preferredCalledName, calledName
		}
		if err := n.establishSession(calledName, n.callingName, fallback); err != nil {
			n.Close()
			return err
		}
	}

	return nil
}

// dial opens the raw TCP connection to ipaddr:port, replacing any existing
// connection. It is shared by Connect and the RETARGET re-dial path.
func (n *NBTTransport) dial(ipaddr net.IP, port int) error {
	// Handle both IPv4 and IPv6 addresses
	var address string
	if ipaddr.To4() != nil {
		// IPv4 address
		address = fmt.Sprintf("%s:%d", ipaddr.String(), port)
	} else {
		// IPv6 address - needs square brackets
		address = fmt.Sprintf("[%s]:%d", ipaddr.String(), port)
	}

	conn, err := net.DialTimeout("tcp", address, n.timeout)
	if err != nil {
		return fmt.Errorf("failed to connect via TCP: %v", err)
	}
	n.conn = conn
	n.closed.Store(false)

	return nil
}

// EstablishSession performs the RFC 1002 4.3 session-establishment handshake on
// the current connection: it sends a SESSION REQUEST (0x81) carrying the
// second-level-encoded CALLED and CALLING NetBIOS names and interprets the
// reply. A POSITIVE SESSION RESPONSE (0x82) completes the handshake; a NEGATIVE
// SESSION RESPONSE (0x83) is returned as the mapped error-code error; and a
// RETARGET SESSION RESPONSE (0x84) re-dials the advertised IP/port and retries,
// up to maxRetargets times.
func (n *NBTTransport) EstablishSession(calledName, callingName string) error {
	return n.establishSession(calledName, callingName, "")
}

func (n *NBTTransport) establishSession(calledName, callingName, fallback string) error {
	if !n.IsConnected() {
		return fmt.Errorf("not connected")
	}

	triedDiscovery := false
	for retargets := 0; ; {
		request, err := buildSessionRequest(calledName, callingName)
		if err != nil {
			return err
		}

		if _, err := n.conn.Write(request); err != nil {
			return fmt.Errorf("failed to send SESSION REQUEST: %v", err)
		}

		messageType, body, err := n.readSessionResponse()
		if err != nil {
			return fmt.Errorf("failed to read SESSION RESPONSE: %v", err)
		}

		switch netbios.SESSION_MESSAGE_TYPE(messageType) {
		case netbios.SESSION_POSITIVE_RESPONSE:
			return nil

		case netbios.SESSION_NEGATIVE_RESPONSE:
			if len(body) < 1 {
				return fmt.Errorf("malformed NEGATIVE SESSION RESPONSE: missing error code")
			}
			code := netbios.NEGATIVE_SESSION_ERROR(body[0])
			if code != netbios.NEGATIVE_SESSION_NOT_LISTENING_ON_CALLED_NAME && code != netbios.NEGATIVE_SESSION_CALLED_NAME_NOT_PRESENT {
				return code
			}
			remote, ok := n.conn.RemoteAddr().(*net.TCPAddr)
			if !ok {
				return code
			}
			retryName := fallback
			fallback = ""
			if retryName == "" && !triedDiscovery && isWildcardCalledName(calledName) {
				// When the wildcard is refused, look up the host's File Server
				// Service (<20>) name via NODE STATUS and retry against it once.
				triedDiscovery = true
				retryName, _ = n.discoverServerName()
			}
			// A negative response closes the connection, so retry on a new one.
			if retryName != "" {
				n.Close()
				if err := n.dial(remote.IP, remote.Port); err == nil {
					calledName = retryName
					continue
				}
			}
			return code

		case netbios.SESSION_RETARGET_RESPONSE:
			retargets++
			if retargets > maxRetargets {
				return fmt.Errorf("NetBIOS session establishment exceeded %d retargets", maxRetargets)
			}
			ip, port, err := parseRetarget(body)
			if err != nil {
				return err
			}
			// Re-dial the advertised endpoint and retry the SESSION REQUEST.
			n.Close()
			if err := n.dial(ip, port); err != nil {
				return fmt.Errorf("failed to re-dial after RETARGET to %s:%d: %v", ip.String(), port, err)
			}
			// The new endpoint may again need name discovery.
			triedDiscovery = false

		default:
			return fmt.Errorf("unexpected NetBIOS session response type 0x%02X (%s)", messageType, netbios.SESSION_MESSAGE_TYPE(messageType))
		}
	}
}

// AcceptSession completes the RFC 1002 4.3 session-establishment handshake on an
// accepted connection, the server-side counterpart of EstablishSession: it reads
// the SESSION REQUEST (0x81), decodes the CALLED and CALLING names it carries,
// and answers either a POSITIVE SESSION RESPONSE (0x82) or a NEGATIVE SESSION
// RESPONSE (0x83).
//
// The CALLED name is accepted when acceptedNames is empty (any name is served),
// when it matches one of acceptedNames case-insensitively, or when it is a
// wildcard such as the "*SMBSERVER" convention that clients use before they know
// a host's real machine name. A name that matches none of these is refused with
// NEGATIVE_SESSION_NOT_LISTENING_ON_CALLED_NAME, mirroring what EstablishSession
// expects to receive and retry against.
//
// Parameters:
//   - acceptedNames: the CALLED names this endpoint answers to; empty accepts any
//
// Returns:
//   - called: the CALLED name the client asked for
//   - calling: the CALLING name the client identified itself with
//   - err: non-nil if the handshake did not complete, in which case the caller
//     should close the connection
func (n *NBTTransport) AcceptSession(acceptedNames []string) (called, calling string, err error) {
	if !n.IsConnected() {
		return "", "", fmt.Errorf("not connected")
	}

	messageType, body, err := n.readFrame()
	if err != nil {
		return "", "", fmt.Errorf("failed to read SESSION REQUEST: %v", err)
	}
	if netbios.SESSION_MESSAGE_TYPE(messageType) != netbios.SESSION_REQUEST {
		return "", "", fmt.Errorf("unexpected NetBIOS session message type 0x%02X (%s), expected SESSION REQUEST", messageType, netbios.SESSION_MESSAGE_TYPE(messageType))
	}

	// RFC 1002 4.3.2: the body is the CALLED name followed by the CALLING name,
	// each second-level encoded. A malformed name is answered with an
	// unspecified-error NEGATIVE response rather than silently dropped, so the
	// client fails with a protocol error instead of a read timeout.
	calledName, calledSuffix, consumed, err := nbns.DecodeSessionServiceName(body)
	if err != nil {
		n.sendNegativeSessionResponse(netbios.NEGATIVE_SESSION_UNSPECIFIED_ERROR)
		return "", "", fmt.Errorf("failed to decode CALLED name: %v", err)
	}
	callingName, _, _, err := nbns.DecodeSessionServiceName(body[consumed:])
	if err != nil {
		n.sendNegativeSessionResponse(netbios.NEGATIVE_SESSION_UNSPECIFIED_ERROR)
		return "", "", fmt.Errorf("failed to decode CALLING name: %v", err)
	}

	// The CALLED name of an SMB session request carries the server-service
	// suffix; anything else is addressed to a different NetBIOS service.
	if calledSuffix != NetBIOSSuffixServer {
		n.sendNegativeSessionResponse(netbios.NEGATIVE_SESSION_CALLED_NAME_NOT_PRESENT)
		return "", "", fmt.Errorf("CALLED name %q has service suffix 0x%02X, expected the server service 0x%02X", calledName, calledSuffix, NetBIOSSuffixServer)
	}

	if !calledNameAccepted(calledName, acceptedNames) {
		n.sendNegativeSessionResponse(netbios.NEGATIVE_SESSION_NOT_LISTENING_ON_CALLED_NAME)
		return "", "", fmt.Errorf("not listening on CALLED name %q", calledName)
	}

	// RFC 1002 4.3.3: a POSITIVE SESSION RESPONSE is a bare header with a zero
	// LENGTH and no body.
	positive := []byte{byte(netbios.SESSION_POSITIVE_RESPONSE), 0x00, 0x00, 0x00}
	if _, err := n.conn.Write(positive); err != nil {
		return "", "", fmt.Errorf("failed to send POSITIVE SESSION RESPONSE: %v", err)
	}

	return calledName, callingName, nil
}

// sendNegativeSessionResponse answers a SESSION REQUEST with a NEGATIVE SESSION
// RESPONSE (RFC 1002 4.3.4): a header with LENGTH 1 followed by the one-byte
// error code. A write failure is discarded because the caller is already
// abandoning the connection on every path that reaches here.
func (n *NBTTransport) sendNegativeSessionResponse(code netbios.NEGATIVE_SESSION_ERROR) {
	//nolint:errcheck // the connection is being abandoned regardless
	n.conn.Write([]byte{byte(netbios.SESSION_NEGATIVE_RESPONSE), 0x00, 0x00, 0x01, byte(code)})
}

// calledNameAccepted reports whether a SESSION REQUEST addressed to calledName
// should be served. An empty acceptedNames list serves any name; a wildcard
// called name is always served, because a client that does not know the host's
// machine name has no better option than the "*SMBSERVER" convention.
func calledNameAccepted(calledName string, acceptedNames []string) bool {
	if len(acceptedNames) == 0 || isWildcardCalledName(calledName) {
		return true
	}
	for _, accepted := range acceptedNames {
		if strings.EqualFold(strings.TrimSpace(accepted), calledName) {
			return true
		}
	}
	return false
}

// isWildcardCalledName reports whether name is a wildcard called name (e.g. the
// "*SMBSERVER" convention), i.e. one a server may legitimately not be listening
// on even though it accepts SMB on its real machine name.
func isWildcardCalledName(name string) bool {
	return strings.HasPrefix(name, "*")
}

// discoverServerName issues a NODE STATUS query (RFC 1002 4.2.17, over UDP 137)
// to the currently connected host and returns its unique File Server Service
// (<20>) NetBIOS name, so a refused "*SMBSERVER" wildcard can be retried against
// the host's real name. It is best-effort: any failure (including UDP 137 being
// filtered) leaves the original NEGATIVE response to stand.
func (n *NBTTransport) discoverServerName() (string, error) {
	host, _, err := net.SplitHostPort(n.conn.RemoteAddr().String())
	if err != nil {
		return "", err
	}

	client := nbns.NewClient()
	if n.timeout > 0 {
		client.Timeout = n.timeout
	}

	result, err := client.NodeStatus(host)
	if err != nil {
		return "", err
	}
	for _, name := range result.Names {
		if name.Suffix == NetBIOSSuffixServer && !name.IsGroup() {
			return name.Name, nil
		}
	}
	return "", fmt.Errorf("no File Server Service name in NODE STATUS response")
}

// buildSessionRequest assembles an RFC 1002 4.3.2 SESSION REQUEST: a 4-byte
// session header (TYPE 0x81, FLAGS 0, LENGTH 68 for the two 34-byte encoded
// names) followed by the second-level-encoded CALLED name (server suffix 0x20)
// and CALLING name (workstation suffix 0x00).
func buildSessionRequest(calledName, callingName string) ([]byte, error) {
	called, err := nbns.EncodeSessionServiceName(calledName, NetBIOSSuffixServer)
	if err != nil {
		return nil, fmt.Errorf("failed to encode called name %q: %v", calledName, err)
	}
	calling, err := nbns.EncodeSessionServiceName(callingName, NetBIOSSuffixWorkstation)
	if err != nil {
		return nil, fmt.Errorf("failed to encode calling name %q: %v", callingName, err)
	}

	length := len(called) + len(calling) // 34 + 34 = 68

	packet := make([]byte, 0, 4+length)
	packet = append(packet, byte(netbios.SESSION_REQUEST)) // TYPE
	packet = append(packet, 0x00)                          // FLAGS (length fits in 16 bits)
	packet = append(packet, byte((length>>8)&0xFF), byte(length&0xFF))
	packet = append(packet, called...)
	packet = append(packet, calling...)

	return packet, nil
}

// parseRetarget decodes the 6-byte RETARGET SESSION RESPONSE body (RFC 1002
// 4.3.5): a 4-byte IPv4 address followed by a 2-byte TCP port, both big-endian.
func parseRetarget(body []byte) (net.IP, int, error) {
	if len(body) < 6 {
		return nil, 0, fmt.Errorf("malformed RETARGET SESSION RESPONSE: need 6 bytes, got %d", len(body))
	}
	ip := net.IPv4(body[0], body[1], body[2], body[3])
	port := int(binary.BigEndian.Uint16(body[4:6]))
	return ip, port, nil
}

// defaultCallingName derives this client's CALLING NetBIOS name from the local
// hostname: the first label, uppercased and truncated to the 15-character
// NetBIOS limit. It falls back to a fixed name when the hostname is unavailable.
func defaultCallingName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return fallbackCallingName
	}
	if i := strings.IndexByte(host, '.'); i >= 0 {
		host = host[:i]
	}
	host = strings.ToUpper(host)
	if len(host) > 15 {
		host = host[:15]
	}
	if host == "" {
		return fallbackCallingName
	}
	return host
}

// SetTimeout bounds Connect and each subsequent Receive: Connect fails if the
// TCP connection cannot be established within d, and Receive fails if a frame
// does not arrive within d. A non-positive d removes the bound (blocking I/O).
func (n *NBTTransport) SetTimeout(d time.Duration) {
	if d < 0 {
		d = 0
	}
	n.timeout = d
}

// Close terminates the NetBIOS over TCP connection
func (n *NBTTransport) Close() error {
	if n.conn != nil && !n.closed.Swap(true) {
		return n.conn.Close()
	}
	return nil
}

// Send transmits data over the NetBIOS over TCP connection with proper NetBIOS header
func (n *NBTTransport) Send(data []byte) (int, error) {
	if !n.IsConnected() {
		return 0, fmt.Errorf("not connected")
	}

	// RFC 1002 4.3.1: the session header is TYPE(8) | FLAGS(8) | LENGTH(16).
	// Bit 0 of the FLAGS byte (E) is the length-extension bit and acts as the
	// high-order 17th bit of LENGTH, so the payload may range from 0 to 131071.
	length := len(data)
	if length > MaxSessionMessageLength {
		return 0, fmt.Errorf("NetBIOS session message too large: %d bytes (max %d)", length, MaxSessionMessageLength)
	}

	// Create NetBIOS header
	header := []byte{}
	// Set message type to Session Message (0x00)
	header = append(header, byte(netbios.SESSION_MESSAGE))
	// Set the FLAGS byte: bit 0 carries the 17th (high-order) length bit
	header = append(header, byte((length>>16)&0x01))
	// Set the low 16 bits of the length in big-endian format
	header = append(header, byte((length>>8)&0xFF))
	header = append(header, byte(length&0xFF))

	newPacket := append(header, data...)

	// Send data
	return n.conn.Write(newPacket)
}

// Receive reads a SESSION MESSAGE from the NetBIOS over TCP connection, handling
// the NetBIOS header. SESSION KEEP ALIVE frames, which RFC 1002 4.3.7 allows at
// any time, are skipped; any other session-service message type is rejected.
func (n *NBTTransport) Receive() ([]byte, error) {
	if !n.IsConnected() {
		return nil, fmt.Errorf("not connected")
	}

	messageType, body, err := n.readSessionResponse()
	if err != nil {
		return nil, err
	}

	// Verify message type is Session Message (0x00)
	if messageType != byte(netbios.SESSION_MESSAGE) {
		return nil, fmt.Errorf("unexpected NetBIOS message type: %d", messageType)
	}

	return body, nil
}

// readSessionResponse reads one NetBIOS session-service response, transparently
// skipping any SESSION KEEP ALIVE (0x85) frames, and returns the message type
// byte together with the frame body.
func (n *NBTTransport) readSessionResponse() (byte, []byte, error) {
	for {
		messageType, body, err := n.readFrame()
		if err != nil {
			return 0, nil, err
		}
		if netbios.SESSION_MESSAGE_TYPE(messageType) == netbios.SESSION_KEEP_ALIVE {
			continue
		}
		return messageType, body, nil
	}
}

// readFrame reads a single NetBIOS session-service frame (4-byte header plus
// body) subject to the configured read deadline and returns the message type
// byte and the body. RFC 1002 4.3.1: bit 0 of the FLAGS byte (header[1]) is the
// length-extension bit, forming the 17th (high-order) bit of the LENGTH field
// carried in header[2..3].
func (n *NBTTransport) readFrame() (byte, []byte, error) {
	// Apply the configured read deadline (a zero deadline blocks forever)
	var deadline time.Time
	if n.timeout > 0 {
		deadline = time.Now().Add(n.timeout)
	}
	if err := n.conn.SetReadDeadline(deadline); err != nil {
		return 0, nil, fmt.Errorf("failed to set read deadline: %v", err)
	}

	// Read NetBIOS header
	header := make([]byte, 4)
	if _, err := io.ReadFull(n.conn, header); err != nil {
		return 0, nil, fmt.Errorf("failed to read NetBIOS header: %v", err)
	}

	messageType := header[0]
	length := (int(header[1]&0x01) << 16) | (int(header[2]) << 8) | int(header[3])

	body := make([]byte, length)
	if _, err := io.ReadFull(n.conn, body); err != nil {
		return 0, nil, fmt.Errorf("failed to read NetBIOS data: %v", err)
	}

	return messageType, body, nil
}

// IsConnected returns whether the NetBIOS transport is currently connected
func (n *NBTTransport) IsConnected() bool {
	return n.conn != nil && !n.closed.Load()
}
