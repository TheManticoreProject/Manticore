package rpcpipe

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"

	"github.com/TheManticoreProject/Manticore/logger"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/rpcserver"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

// ShareEntry is one share as an enumeration reports it.
//
// It is this package's own shape rather than the SMB server's, so a caller can
// serve a share list that has nothing to do with a running server — a test, or a
// host whose shares live elsewhere — and the services below depend on a list and
// not on where the list came from.
type ShareEntry struct {
	// Name is the share name a client connects to.
	Name string

	// Comment is the remark reported beside it.
	Comment string

	// Type is what the share is, as an STYPE_* value.
	Type uint32
}

// Options configures a Handler.
type Options struct {
	// ServerName is the host name the built-in RPC services report.
	ServerName string
	// ServerComment is the public remark reported at levels 101 and 102.
	ServerComment string

	// DomainName is the workgroup or domain wkssvc reports.
	DomainName string

	// VersionMajor and VersionMinor are the version reported by the built-in RPC
	// services. Both zero selects the default 6.3 (Windows Server 2012 R2), which
	// matches the SMB1 server's default NativeOS identity, because a client
	// displays the number and one of zero reads as missing rather than as a
	// version.
	VersionMajor uint32
	VersionMinor uint32

	// AuthorizeSrvsvc grants a privileged request to a verified SMB account.
	// It may be called concurrently. Nil denies privileged requests.
	AuthorizeSrvsvc func(domain, username string, opnum uint16, level uint32) bool

	// ServerInfo102 configures the additional fields for NetrServerGetInfo
	// level 102. The handler copies it, supplies the shared basic fields from
	// its server configuration, and reports zero licenses. Nil denies this level.
	ServerInfo102 *mssrvs.SERVER_INFO_102

	// Shares supplies the shares an enumeration reports, called afresh on each
	// call so a share added later appears without the handler being told.
	//
	// Nil reports an empty list, which is what an endpoint with no share source
	// should say rather than failing.
	Shares func() []ShareEntry

	// ShareDetails supplies the explicitly configured path, use counts and
	// security descriptor for authorized NetrShareEnum levels 2 and 502. The
	// basic share list supplies names, types and remarks. The other fields in
	// the returned template are ignored. Nil leaves these levels unavailable.
	// The callback may be called concurrently. Its descriptor bytes are copied.
	ShareDetails func(name string) mssrvs.SHARE_INFO_502_I

	// Services are further RPC interfaces to serve, keyed by pipe name.
	//
	// A name that is one of the built-in pipes adds its interfaces to that pipe,
	// and any other name adds a pipe. A pipe may carry several interfaces: a bind
	// picks one of them and the requests after it are dispatched by the
	// presentation context it negotiated, so a caller can serve its own interface
	// over IPC$ without writing a PipeHandler.
	Services map[string][]rpcserver.Service

	// NTLM, when set, makes every pipe accept NTLM-authenticated binds at the
	// connect, packet, integrity and privacy levels. Nil refuses authenticated
	// binds, which a client over SMB rarely needs: the pipe is already reached
	// through an authenticated SMB session.
	NTLM *rpcserver.NTLMAuth
}

// defaultVersionMajor and defaultVersionMinor are the version reported when the
// caller names none. See Options.VersionMajor. This is 6.3 (Windows Server 2012
// R2) to agree with the SMB1 server's default NativeOS / NativeLanMan strings,
// which name Server 2012 R2: a wkssvc version that disagreed with the NativeOS
// identity on the same host was a server fingerprint.
const (
	defaultVersionMajor = 6
	defaultVersionMinor = 3
)

// Handler and Session must satisfy the server's pipe contract, which is the whole
// point of the package: a mismatch is a compile error here rather than a share
// that refuses every pipe at run time.
var (
	_ server.AuthenticatedPipeHandler = (*Handler)(nil)
	_ server.PipeSession              = (*Session)(nil)
)

// Handler answers RPC calls on the pipes of an IPC$ share.
//
// It satisfies the PipeHandler interface of network/smb/smb_v10/server, so a
// share carrying one serves srvsvc and wkssvc:
//
//	srv.AddShare(&server.Share{
//	    Name:  "IPC$",
//	    Type:  server.ShareTypeNamedPipe,
//	    Pipes: rpcpipe.ForServer(srv, rpcpipe.Options{ServerName: "FILESERVER"}),
//	})
//
// A Handler is safe for concurrent use, which it has to be: one is reachable from
// every connection the server accepts.
type Handler struct {
	// endpoints maps a normalised pipe name to the dispatcher answering it. It is
	// written once by New and only read afterwards, which is what makes a Handler
	// safe to share: everything a client establishes lives on the Session its
	// open returns.
	endpoints map[string]*rpcserver.Dispatcher
}

// SupportsRemoteRPCAPIs reports whether this handler has DCE/RPC endpoints.
func (h *Handler) SupportsRemoteRPCAPIs() bool {
	return h != nil && len(h.endpoints) > 0
}

// New builds a Handler serving srvsvc and wkssvc.
//
// Parameters:
//   - options: the names to report and where to read shares from
//
// Returns:
//   - The handler
func New(options Options) *Handler {
	return newHandler(options, options.ServerName)
}

func newHandler(options Options, srvsvcName string) *Handler {
	shares := options.Shares
	if shares == nil {
		shares = func() []ShareEntry { return nil }
	}

	versionMajor, versionMinor := options.VersionMajor, options.VersionMinor
	if versionMajor == 0 && versionMinor == 0 {
		versionMajor, versionMinor = defaultVersionMajor, defaultVersionMinor
	}
	var serverInfo102 *mssrvs.SERVER_INFO_102
	if options.ServerInfo102 != nil {
		configured := *options.ServerInfo102
		serverInfo102 = &configured
	}

	served := map[string][]rpcserver.Service{
		"srvsvc": {&srvsvcService{
			shares:        shares,
			shareDetails:  options.ShareDetails,
			serverName:    srvsvcName,
			serverComment: options.ServerComment,
			versionMajor:  versionMajor,
			versionMinor:  versionMinor,
			authorize:     options.AuthorizeSrvsvc,
			serverInfo102: serverInfo102,
		}},
		"wkssvc": {&wkssvcService{
			serverName:   options.ServerName,
			domainName:   options.DomainName,
			versionMajor: versionMajor,
			versionMinor: versionMinor,
		}},
	}
	for name, services := range options.Services {
		endpoint := normalisePipeName(name)
		if endpoint == "" || len(services) == 0 {
			continue
		}
		served[endpoint] = append(served[endpoint], services...)
	}

	endpoints := make(map[string]*rpcserver.Dispatcher, len(served))
	for endpoint, services := range served {
		dispatcher := rpcserver.New(services...)
		if options.NTLM != nil {
			dispatcher.EnableNTLM(*options.NTLM)
		}
		endpoints[endpoint] = dispatcher
	}
	return &Handler{endpoints: endpoints}
}

// ForServer builds a Handler whose share enumeration reports a server's own
// shares.
//
// It fills Options.Shares from the server, leaving anything the caller already
// set in place, so a share registered with AddShare appears in an enumeration
// without being described twice. NetrServerGetInfo uses the server's configured
// name when Options.ServerName is empty.
//
// Parameters:
//   - srv: the server whose shares an enumeration should report
//   - options: the rest of the configuration
//
// Returns:
//   - The handler
func ForServer(srv *server.Server, options Options) *Handler {
	serverName := options.ServerName
	if srv != nil {
		if options.Shares == nil {
			options.Shares = func() []ShareEntry { return sharesOf(srv) }
		}
		if serverName == "" {
			serverName = srv.Config().ServerName
		}
	}
	return newHandler(options, serverName)
}

// sharesOf converts a server's registered shares into enumeration entries.
func sharesOf(srv *server.Server) []ShareEntry {
	registered := srv.Shares()
	entries := make([]ShareEntry, 0, len(registered))
	for _, share := range registered {
		if share == nil {
			continue
		}
		entries = append(entries, ShareEntry{
			Name:    share.Name,
			Comment: share.Comment,
			Type:    ShareTypeOf(share.Name, share.Type),
		})
	}
	return entries
}

// OpenPipe opens one instance of a pipe.
//
// The session it returns owns this client's RPC association: what its bind
// negotiates is remembered for the requests that follow, and two opens of the
// same pipe negotiate independently.
//
// Parameters:
//   - name: the pipe, in any of the forms a client names one
//
// Returns:
//   - The session, or an error naming the pipe when this handler does not serve
//     it
func (h *Handler) OpenPipe(name string) (server.PipeSession, error) {
	return h.OpenPipeForPeer(name, "")
}

// OpenPipeForPeer opens a pipe whose RPC association can join a group held by
// another live pipe open that the SMB transport identifies as the same peer.
func (h *Handler) OpenPipeForPeer(name, peer string) (server.PipeSession, error) {
	return h.openPipe(context.Background(), name, peer)
}

type pipeIdentityKey struct{}

// OpenPipeForIdentity opens a pipe for an account verified by SMB session setup.
// The identity is scoped to the new RPC association.
func (h *Handler) OpenPipeForIdentity(name, peer string, identity server.PipeIdentity) (server.PipeSession, error) {
	return h.openPipe(context.WithValue(context.Background(), pipeIdentityKey{}, identity), name, peer)
}

func (h *Handler) openPipe(ctx context.Context, name, peer string) (server.PipeSession, error) {
	endpoint := normalisePipeName(name)
	dispatcher, served := h.endpoints[endpoint]
	if !served {
		// "not found" is the wording the server maps to
		// STATUS_OBJECT_NAME_NOT_FOUND, which is what a client asking for a pipe
		// that does not exist should be told.
		return nil, fmt.Errorf("pipe %q not found", name)
	}

	logger.Debugf("rpcpipe: opened %q", endpoint)
	address := `\PIPE\` + strings.ReplaceAll(endpoint, "/", `\`)
	return &Session{name: endpoint, association: dispatcher.OpenWithContext(ctx, address, peer)}, nil
}

// Session is one open of a pipe served by a Handler.
//
// It holds the RPC association for that open, which is the whole reason a session
// exists: a bind establishes the presentation contexts and the fragment size the
// requests after it are read against, and those belong to one client's open rather
// than to the pipe.
type Session struct {
	// name is the pipe this session is an open of, for the log lines and errors
	// that name it.
	name string

	// association is this open's RPC conversation with the endpoint.
	association *rpcserver.Association

	// pending is the part of the last answer not yet handed to the caller. An
	// answer past the caller's ceiling is handed over in parts, and the caller
	// collects each further part by transacting again with no input.
	pending []byte

	// mutex guards closed. A session belongs to one open on one connection, so
	// the server does not use one from two goroutines; the guard is here so a
	// caller that does still gets an error rather than a race.
	mutex  sync.Mutex
	closed bool
}

// Transact answers one RPC exchange on this open.
//
// A call with no input while part of the last answer is still held returns the
// next part of that answer instead, which is how the caller collects an answer
// larger than maxOutput.
//
// Parameters:
//   - input: the request PDU the client wrote, or nothing to continue an answer
//   - maxOutput: the largest answer the caller will take in one exchange
//
// Returns:
//   - The reply PDUs, whether more of the answer remains, and an error only when
//     the session is closed or the request is not a PDU at all
func (s *Session) Transact(input []byte, maxOutput int) ([]byte, bool, error) {
	if s.isClosed() {
		return nil, false, fmt.Errorf("pipe %q: the session is closed", s.name)
	}

	if len(input) == 0 && len(s.pending) > 0 {
		output, more := s.nextPart(maxOutput)
		logger.Debugf("rpcpipe: %q returned %d more bytes of its answer, more remains=%t", s.name, len(output), more)
		return output, more, nil
	}

	// A new request starts a new answer. The caller collects one answer before
	// sending another, so anything still held is an answer it abandoned.
	s.pending = nil

	reply, err := s.association.Handle(input)
	if err != nil {
		return nil, false, fmt.Errorf("pipe %q: %w", s.name, err)
	}

	// An answer past the caller's ceiling is handed over in parts and reported as
	// incomplete, which is the contract: the caller tells the client more remains
	// and collects the rest from here as the client reads it off the handle.
	s.pending = reply
	output, more := s.nextPart(maxOutput)
	if more {
		logger.Debugf("rpcpipe: %q answered with %d bytes, handing over the %d the caller allows",
			s.name, len(reply), len(output))
		return output, true, nil
	}

	logger.Debugf("rpcpipe: %q answered %d request bytes with %d", s.name, len(input), len(reply))
	return output, false, nil
}

// nextPart removes the next PDU of the held answer, or at most maxOutput bytes
// of it when maxOutput is positive and smaller, and reports whether any is left.
//
// Each part is one PDU because the pipe is message mode: on Windows every
// fragment of a reply is its own message and a read returns at most one, and
// clients such as impacket rely on that, parsing a read as a single PDU.
func (s *Session) nextPart(maxOutput int) ([]byte, bool) {
	part := s.pending
	if len(part) >= pdu.HeaderSize {
		if fragLength := int(binary.LittleEndian.Uint16(part[8:10])); fragLength >= pdu.HeaderSize && fragLength < len(part) {
			part = part[:fragLength:fragLength]
		}
	}
	if maxOutput > 0 && len(part) > maxOutput {
		part = part[:maxOutput:maxOutput]
	}
	s.pending = s.pending[len(part):]
	if len(s.pending) == 0 {
		s.pending = nil
	}
	return part, s.pending != nil
}

// Close releases the session. It is safe to call more than once.
func (s *Session) Close() error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	// pending is left alone: only Transact touches it, and Transact refuses a
	// closed session before reading it.
	s.closed = true
	return s.association.Close()
}

// Bound reports how many presentation contexts this open has negotiated, which is
// zero until its client binds.
func (s *Session) Bound() int {
	return s.association.Bound()
}

// MaximalAccess reports the data access available on this RPC pipe.
func (s *Session) MaximalAccess() uint32 {
	return fileflags.FILE_READ_DATA | fileflags.FILE_WRITE_DATA | fileflags.SYNCHRONIZE
}

// isClosed reports whether Close has been called.
func (s *Session) isClosed() bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.closed
}

// Pipes returns the pipe names this handler serves, sorted for a stable listing.
func (h *Handler) Pipes() []string {
	names := make([]string, 0, len(h.endpoints))
	for name := range h.endpoints {
		names = append(names, name)
	}
	sortStrings(names)
	return names
}

// sortStrings sorts in place. It is an insertion sort because the slice holds two
// elements and a dependency on sort for that would be noise.
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// normalisePipeName reduces the forms a client names a pipe in to the endpoint
// name.
//
// The SMB server already strips the leading separator and the PIPE element, but
// a caller may hand over any of the forms a client sends, and the comparison is
// case-insensitive because pipe names are.
func normalisePipeName(name string) string {
	trimmed := strings.Trim(strings.ReplaceAll(name, `\`, "/"), "/")

	upper := strings.ToUpper(trimmed)
	switch {
	case upper == "PIPE":
		// The pipe directory itself, which names no pipe. Without this it would
		// normalise to "pipe" and a caller could register an endpoint under it.
		return ""
	case strings.HasPrefix(upper, "PIPE/"):
		trimmed = trimmed[len("PIPE/"):]
	}
	return strings.ToLower(strings.Trim(trimmed, "/"))
}
