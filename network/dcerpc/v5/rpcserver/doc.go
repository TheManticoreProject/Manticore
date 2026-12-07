// Package rpcserver answers connection-oriented DCE/RPC calls.
//
// It is the server side of what network/dcerpc/v5/client sends: it reads a bind or
// a request PDU, hands the request's stub to a registered Service, and frames the
// reply. It knows nothing about how the bytes arrived, so the same Dispatcher
// serves an interface over an SMB named pipe, over TCP, or over anything else that
// can hand it one PDU and take one back.
//
// # Dispatchers and associations
//
// A Dispatcher holds an endpoint's interfaces and active association groups.
// Dispatcher.Open starts an Association for one transport connection. It holds
// the presentation contexts and fragment sizes that the connection negotiated.
// Association.Handle answers a PDU.
//
// The split is what the transport dictates. A caller knows what one client is —
// one open of a named pipe, one TCP connection — and the Dispatcher does not, so
// the caller opens an association per client and the endpoint's interface table is
// shared between them. A bind and the requests after it therefore land on the same
// association, which is what makes them one conversation; a request naming a
// context its association never negotiated is faulted with
// nca_s_fault_context_mismatch rather than guessed at.
// Dispatcher.OpenWithEndpoint lets the transport supply its primary endpoint
// for the secondary address in the bind acknowledgement. A transport that can
// identify peers across connections can use Dispatcher.OpenWithPeer to allow
// joins to an existing group. Association.Close releases the membership when
// the transport connection ends.
//
// # What a Service is
//
// A Service is one RPC interface: an abstract syntax that identifies it, and a
// Call that runs one opnum against a request stub and returns a response stub. The
// NDR marshalling of those stubs is the Service's business — network/dcerpc/ndr
// does it, and the structures in windows/protocols/... describe the parameters —
// so a Service is the interface's methods and nothing else.
//
// # Authentication
//
// An endpoint accepts authenticated binds for its configured providers. With
// EnableNTLM it accepts RPC_C_AUTHN_WINNT (auth_type 10) at the connect,
// packet, integrity and privacy levels: the bind_ack carries the CHALLENGE, the
// client's AUTH3 carries the AUTHENTICATE, which is verified against
// NTLMAuth.CredentialLookup, and at the packet levels every request fragment is
// verified (and at privacy decrypted) and every response fragment signed (and
// sealed). Setting NTLMAuth.AllowSPNEGONTLM also enables RPC_C_AUTHN_GSS_NEGOTIATE
// (auth_type 9) with NTLM. The server verifies credentials locally, checks the
// mechanism-list MIC when required, and continues the bind with authenticated
// alter_context PDUs carrying the same security context and protection level.
// Protected NTLM calls use full-PDU signatures. Windows negotiates header
// signing for integrity and privacy calls.
//
// EnableKerberos accepts RPC_C_AUTHN_GSS_KERBEROS (auth_type 16) at CONNECT
// for the configured service principal. It verifies the ticket and
// authenticator, including replay checks, before serving a call. A native
// Windows DCE-style exchange completes in an authenticated alter_context.
// The same service credentials enable DCE-style Kerberos SPNEGO at packet
// integrity and, for AES-SHA1 enctypes, packet privacy. Both levels require
// negotiated header signing. Each request and response authenticates the
// header, padded stub and security trailer. Privacy also seals the padded stub.
// The first protected call on a presentation context identifies its bound
// interface in a signed verification trailer, which the dispatcher removes
// before invoking the service.
//
// Requests on an association with incomplete authentication or a bad verifier
// are faulted with nca_s_fault_access_denied. The call level (3) is refused, as
// is NTLM privacy without 128-bit keys. A rebind must preserve the negotiated
// protection level. An authenticated association's PDUs are
// processed one at a time, since its security context advances with every PDU
// in wire order.
//
// A request arriving in fragments is reassembled before the Service sees it, up
// to MaxRequestStub bytes. The association does not multiplex calls, so one
// request is assembled at a time; a fragment that does not continue it (another
// call_id, context or opnum) is answered with nca_s_proto_error and abandons it.
// A first fragment on a context the association never bound is refused at once
// with nca_s_fault_context_mismatch. A whole request, a bind or alter_context,
// and an orphaned PDU each abandon the request in progress; the orphaned PDU is
// not answered. A co_cancel is also consumed without a reply but does not alter
// partial reassembly. Replies are fragmented to the size the bind negotiated.
//
// Only the NDR (little-endian, version 2) transfer syntax is accepted. NDR64 is
// declined at bind time rather than accepted and then misencoded, which is the
// only useful answer when the encoder in use speaks one of the two.
//
// References:
//   - [C706] DCE 1.1 RPC, chapter 12 (connection-oriented protocol):
//     https://pubs.opengroup.org/onlinepubs/9629399/
//   - [MS-RPCE] Remote Procedure Call Protocol Extensions:
//     https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-rpce/290c38b1-92fe-4229-91e6-4fc376ea09c4
package rpcserver
