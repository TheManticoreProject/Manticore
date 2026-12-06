// Package server implements the server side of SMB 2.0.2 through 3.1.1.
//
// A Server serves disk shares backed by the FileSystem implementations of the
// SMB1 server package (network/smb/smb_v10/server), so both protocols share one
// storage model and one path containment check. IPC$ is always present, and a
// CREATE on it opens a named pipe served by Config.Pipes, which defaults to the
// SMB1 server's rpcpipe handler (srvsvc and wkssvc), so share enumeration works.
// A pipe carries messages through WRITE, READ and FSCTL_PIPE_TRANSCEIVE.
//
// Served: the SMB1 to SMB2 negotiate upgrade, every dialect from 2.0.2 to 3.1.1
// with the 3.1.1 negotiate contexts and pre-authentication integrity, NTLM and
// Kerberos session setup over SPNEGO with guest and anonymous policies, tree
// connect, CREATE, CLOSE, READ, WRITE, FLUSH, byte-range LOCK, QUERY_INFO, SET_INFO,
// QUERY_DIRECTORY, CHANGE_NOTIFY (through a FileSystem that implements the SMB1
// package's Watcher), CANCEL, ECHO, compounded requests, credits, signing (HMAC-SHA256,
// AES-CMAC, AES-GMAC), TRANSFORM_HEADER encryption (AES-CCM and AES-GCM) and the
// secure negotiate validation of 3.0 and 3.0.2.
//
// Access rights, share modes and read-only shares are enforced: a handle is
// granted the rights its CREATE asked for and refused an operation outside them,
// and an open whose share mode conflicts with another is refused with
// STATUS_SHARING_VIOLATION.
//
// Oplocks are granted at level II and leases with read caching only. Byte-range
// locks inside a file's allocation prevent new grants and break incompatible
// grants, as do changes through other handles. These breaks do not wait for
// acknowledgments. Unsolicited acknowledgments return a protocol error.
//
// A Handler chain runs before the built-in dispatch, as in the SMB1 server, so a
// caller can observe or answer any request — CaptureHandler uses it to harvest
// NTLM responses — and ServeConn serves an already established transport, for a
// proxy that owns the socket.
//
// Contended single-range LOCK requests can wait asynchronously. Pipe handles accept READ, WRITE,
// IOCTL and CLOSE. Multichannel session binding returns STATUS_REQUEST_NOT_ACCEPTED.
// Durable-handle create contexts result in ordinary handles.
//
// Source: https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-smb2/
package server
