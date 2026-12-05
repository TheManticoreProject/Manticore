package server

import (
	"errors"
	"io"
	"time"

	"github.com/TheManticoreProject/Manticore/logger"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	msdtyp "github.com/TheManticoreProject/Manticore/windows/ms-dtyp"
)

// Resource types reported in a create response ([MS-CIFS] 2.2.4.64.2).
const (
	resourceTypeDisk = 0x0000
)

// treeFor resolves the tree a request acts on, and the disk share behind it.
//
// Every file command needs the same three things established — a tree, a disk
// share, and a file system — so they are checked once here rather than at the top
// of each handler where one could be forgotten.
func (c *Connection) treeFor(req *message.Message) (*Tree, nt_status.NT_STATUS) {
	tree, status := c.anyTreeFor(req)
	if status != nt_status.NT_STATUS_SUCCESS {
		return nil, status
	}
	if tree.Share.Type != ShareTypeDisk || tree.Share.FS == nil {
		return nil, nt_status.NT_STATUS_BAD_DEVICE_TYPE
	}
	return tree, nt_status.NT_STATUS_SUCCESS
}

// anyTreeFor resolves the tree a request names, whatever kind of share it is.
//
// Only the commands that serve more than one kind of share use this — an open,
// which reaches a file on a disk share and a pipe on a pipe share. Everything
// else goes through treeFor and gets the disk check for free, which is what keeps
// a file-system handler from being reached with a nil FS.
func (c *Connection) anyTreeFor(req *message.Message) (*Tree, nt_status.NT_STATUS) {
	tree := c.Tree(uint16(req.Header.TID))
	if tree == nil {
		return nil, nt_status.NT_STATUS_SMB_BAD_TID
	}
	// A tree belongs to the session that opened it: another session's identifier
	// must not reach it, even on the same connection.
	if tree.SessionUID != uint16(req.Header.UID) {
		logger.Debugf("SMB1 server: %s used TID 0x%04X from UID 0x%04X, which does not own it",
			c.Remote, tree.TID, uint16(req.Header.UID))
		return nil, nt_status.NT_STATUS_SMB_BAD_TID
	}
	return tree, nt_status.NT_STATUS_SUCCESS
}

// openFor resolves the handle a request acts on, checking it belongs to the tree
// the request named and that the tree belongs to the request's session.
func (c *Connection) openFor(req *message.Message, fid uint16) (*Open, nt_status.NT_STATUS) {
	open := c.Open(fid)
	if open == nil {
		return nil, nt_status.NT_STATUS_SMB_BAD_FID
	}
	if open.Tree == nil || open.Tree.TID != uint16(req.Header.TID) {
		logger.Debugf("SMB1 server: %s used FID 0x%04X on TID 0x%04X, which does not hold it",
			c.Remote, fid, uint16(req.Header.TID))
		return nil, nt_status.NT_STATUS_SMB_BAD_FID
	}
	// Matching the TID is not enough: the handles and trees of every session on
	// a connection share one table, so another session quoting the owner's TID
	// would reach the handle. The tree is resolved through anyTreeFor, the single
	// place a TID's owning session is checked.
	tree, status := c.anyTreeFor(req)
	if status != nt_status.NT_STATUS_SUCCESS {
		return nil, status
	}
	if open.Tree != tree {
		return nil, nt_status.NT_STATUS_SMB_BAD_FID
	}
	return open, nt_status.NT_STATUS_SUCCESS
}

// statusForFSError maps a backend failure onto the protocol status that describes
// it, so a client sees a meaningful refusal rather than a generic one.
func statusForFSError(err error) nt_status.NT_STATUS {
	switch {
	case err == nil:
		return nt_status.NT_STATUS_SUCCESS
	case errors.Is(err, ErrNotFound):
		return nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND
	case errors.Is(err, ErrExists):
		return nt_status.NT_STATUS_OBJECT_NAME_COLLISION
	case errors.Is(err, ErrNotDirectory):
		return nt_status.NT_STATUS_NOT_A_DIRECTORY
	case errors.Is(err, ErrIsDirectory):
		return nt_status.NT_STATUS_FILE_IS_A_DIRECTORY
	case errors.Is(err, ErrNotEmpty):
		return nt_status.NT_STATUS_DIRECTORY_NOT_EMPTY
	case errors.Is(err, ErrCannotDelete):
		return nt_status.NT_STATUS_CANNOT_DELETE
	case errors.Is(err, ErrReadOnly):
		return nt_status.NT_STATUS_MEDIA_WRITE_PROTECTED
	case errors.Is(err, ErrDiskFull):
		return nt_status.NT_STATUS_DISK_FULL
	case errors.Is(err, ErrAccessDenied):
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	return nt_status.NT_STATUS_UNSUCCESSFUL
}

// openFlagsFor translates a create request's access and options into what a
// backend needs.
//
// The disposition decides what happens about existence, and the options decide
// what the target must be. A request whose options contradict each other is
// refused rather than resolved arbitrarily.
func openFlagsFor(desiredAccess, createDisposition, createOptions uint32) (OpenFlags, nt_status.NT_STATUS) {
	flags := OpenFlags{
		Read:  desiredAccess&(fileflags.GENERIC_READ|fileflags.GENERIC_ALL|fileflags.FILE_READ_DATA) != 0,
		Write: desiredAccess&(fileflags.GENERIC_WRITE|fileflags.GENERIC_ALL|fileflags.FILE_WRITE_DATA|fileflags.FILE_APPEND_DATA) != 0,
	}
	// An open that asked for nothing in particular still reads: a client commonly
	// opens purely to query, and refusing that would break it.
	if !flags.Read && !flags.Write {
		flags.Read = true
	}

	switch createDisposition {
	case fileflags.FILE_OPEN:
		// Must exist.
	case fileflags.FILE_CREATE:
		flags.Create, flags.CreateNew = true, true
	case fileflags.FILE_OPEN_IF:
		flags.Create = true
	case fileflags.FILE_OVERWRITE:
		flags.Truncate = true
	case fileflags.FILE_OVERWRITE_IF, fileflags.FILE_SUPERSEDE:
		flags.Create, flags.Truncate = true, true
	default:
		return OpenFlags{}, nt_status.NT_STATUS_INVALID_PARAMETER
	}

	flags.Directory = createOptions&fileflags.FILE_DIRECTORY_FILE != 0
	flags.NonDirectory = createOptions&fileflags.FILE_NON_DIRECTORY_FILE != 0
	if flags.Directory && flags.NonDirectory {
		return OpenFlags{}, nt_status.NT_STATUS_INVALID_PARAMETER
	}
	// Creating or truncating a directory is not a thing.
	if flags.Directory && flags.Truncate {
		return OpenFlags{}, nt_status.NT_STATUS_INVALID_PARAMETER
	}

	return flags, nt_status.NT_STATUS_SUCCESS
}

// accessMaximumAllowed is the MAXIMUM_ALLOWED access mask bit, [MS-DTYP] section
// 2.4.3, which grants whatever the caller may have and so includes DELETE.
const accessMaximumAllowed = 0x02000000

const (
	ntCreateRequestExtendedResponse = 0x00000010 // MS-SMB 2.2.4.9.1
	ntCreateNoEAs                   = 0x0001     // MS-SMB 2.2.4.9.2
	ntCreateNoSubstreams            = 0x0002
	ntCreateNoReparseTag            = 0x0004
)

// accessIncludesDelete reports whether an NT access mask asks for DELETE, directly
// or through GENERIC_ALL or MAXIMUM_ALLOWED.
func accessIncludesDelete(desiredAccess uint32) bool {
	return desiredAccess&(fileflags.DELETE|fileflags.GENERIC_ALL|accessMaximumAllowed) != 0
}

// deleteOnCloseStatus decides whether a create may set FILE_DELETE_ON_CLOSE.
//
// Delete-on-close deletes the file when the handle closes, so it is a delete and
// is held to what a delete needs. It requires DELETE access, as [MS-FSA] section
// 2.1.5.1 and [MS-SMB2] section 3.3.5.9 do, with the same STATUS_ACCESS_DENIED
// the SMB2 server returns; and a read-only share refuses it with
// STATUS_CANNOT_DELETE, the status [MS-FSA] section 2.1.5.1.2.1 names for
// delete-on-close on a read-only volume. Without either check a client
// holding only read access deleted files from a read-only share by opening them.
//
// Parameters:
//   - desiredAccess: the access mask the create asked for
//   - createOptions: the create's CreateOptions
//   - readOnly: whether the share is read-only
//
// Returns:
//   - NT_STATUS_SUCCESS if the create may proceed, or the status refusing it
func deleteOnCloseStatus(desiredAccess, createOptions uint32, readOnly bool) nt_status.NT_STATUS {
	if createOptions&fileflags.FILE_DELETE_ON_CLOSE == 0 {
		return nt_status.NT_STATUS_SUCCESS
	}
	if !accessIncludesDelete(desiredAccess) {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	if readOnly {
		return nt_status.NT_STATUS_CANNOT_DELETE
	}
	return nt_status.NT_STATUS_SUCCESS
}

// handleNtCreateAndx answers SMB_COM_NT_CREATE_ANDX: the open path, which creates
// or opens a file or directory and returns the handle a client acts through.
//
// Source: https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-cifs/e1d7f4a5-c9d8-4a4e-9b0e-0e8f3f2a4c5d
func handleNtCreateAndx(conn *Connection, w ResponseWriter, req *message.Message) nt_status.NT_STATUS {
	request, ok := req.Command.(*commands.NtCreateAndxRequest)
	if !ok {
		return nt_status.NT_STATUS_INVALID_SMB
	}

	// An open is the one command that serves both kinds of share, so it resolves
	// the tree without the disk check and applies its own.
	tree, status := conn.anyTreeFor(req)
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}

	// Unicode is a per-request property, not a per-connection one: this
	// repository's client sends file-I/O messages in OEM even when the connection
	// negotiated Unicode, so the request's own flag is what governs.
	requested := decodeWireString(request.FileName.Buffer, req.Header.Flags2.IsUnicode())

	// A pipe share has no file system behind it, so it takes a different path
	// entirely: what a client opens there is a pipe, and the handle it gets back
	// is what a later transaction names.
	extended := request.Flags&ntCreateRequestExtendedResponse != 0
	if tree.Share.Type == ShareTypeNamedPipe {
		return conn.openPipe(w, tree, requested, extended)
	}
	if tree.Share.Type != ShareTypeDisk || tree.Share.FS == nil {
		return nt_status.NT_STATUS_BAD_DEVICE_TYPE
	}

	path, err := resolvePath(requested)
	if err != nil {
		logger.Debugf("SMB1 server: %s asked to open %q, which is refused: %v",
			conn.Remote, requested, err)
		return nt_status.NT_STATUS_OBJECT_PATH_SYNTAX_BAD
	}

	flags, status := openFlagsFor(uint32(request.DesiredAccess), uint32(request.CreateDisposition), uint32(request.CreateOptions))
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}

	// A read-only share refuses a modifying open whatever access the client asked
	// for. Enforced here rather than in the backend so a backend cannot forget it.
	if tree.Share.ReadOnly && (flags.Write || flags.Create || flags.CreateNew || flags.Truncate) {
		logger.Debugf("SMB1 server: %s asked to open %q for writing on read-only share %q",
			conn.Remote, path, tree.Share.Name)
		return nt_status.NT_STATUS_MEDIA_WRITE_PROTECTED
	}
	if status := deleteOnCloseStatus(uint32(request.DesiredAccess), uint32(request.CreateOptions), tree.Share.ReadOnly); status != nt_status.NT_STATUS_SUCCESS {
		logger.Debugf("SMB1 server: %s asked to open %q delete-on-close on %q, which is refused",
			conn.Remote, path, tree.Share.Name)
		return status
	}

	// Whether the target existed decides what the response reports it did.
	existing, statErr := tree.Share.FS.Stat(path)
	existed := statErr == nil
	if existed && uint32(request.CreateOptions)&fileflags.FILE_DELETE_ON_CLOSE != 0 && !existing.IsDir && existing.ReadOnly {
		logger.Debugf("SMB1 server: %s asked to open read-only %q delete-on-close, which is refused", conn.Remote, path)
		return statusForFSError(ErrCannotDelete)
	}

	file, err := tree.Share.FS.Open(path, flags)
	if err != nil {
		logger.Debugf("SMB1 server: %s could not open %q on %q: %v", conn.Remote, path, tree.Share.Name, err)
		return statusForFSError(err)
	}

	attr, err := file.Stat()
	if err != nil {
		file.Close()
		return statusForFSError(err)
	}

	fid, err := conn.fids.Allocate()
	if err != nil {
		file.Close()
		logger.Warnf("SMB1 server: refusing an open from %s: %v", conn.Remote, err)
		return nt_status.NT_STATUS_TOO_MANY_OPENED_FILES
	}

	open := &Open{
		FID:           fid,
		Tree:          tree,
		Path:          path,
		File:          file,
		IsDirectory:   attr.IsDir,
		Readable:      flags.Read,
		Writable:      flags.Write && !tree.Share.ReadOnly,
		Deletable:     accessIncludesDelete(uint32(request.DesiredAccess)) && !tree.Share.ReadOnly,
		DeleteOnClose: uint32(request.CreateOptions)&fileflags.FILE_DELETE_ON_CLOSE != 0,
		Created:       time.Now().UTC(),
	}
	conn.addOpen(open)

	logger.Debugf("SMB1 server: %s opened %q on %q as FID 0x%04X", conn.Remote, path, tree.Share.Name, fid)

	// An open that can change the file withdraws everyone else's promise that
	// nothing will. This handle keeps whatever it is granted below.
	if open.Writable || flags.Truncate {
		conn.breakOplocksOn(tree.Share, path, open)
	}

	response := commands.NewNtCreateAndxResponse()
	response.FID = types.USHORT(fid)
	response.OpLockLevel = types.UCHAR(conn.grantOplock(open, uint16(req.Header.UID), uint32(request.Flags)))
	response.CreateDisposition = types.ULONG(createActionFor(existed, flags))
	response.CreateTime = *msdtyp.NewFILETIMEFromTime(attr.Created)
	response.LastAccessTime = *msdtyp.NewFILETIMEFromTime(attr.Accessed)
	response.LastWriteTime = *msdtyp.NewFILETIMEFromTime(attr.Modified)
	response.LastChangeTime = *msdtyp.NewFILETIMEFromTime(attr.Changed)
	response.ExtFileAttributes = types.SMB_EXT_FILE_ATTR(attributesFor(attr))
	response.AllocationSize = types.LARGE_INTEGER{QuadPart: uint64(attr.AllocationSize)}
	response.EndOfFile = types.LARGE_INTEGER{QuadPart: uint64(attr.Size)}
	response.ResourceType = types.USHORT(resourceTypeDisk)
	if attr.IsDir {
		response.Directory = types.UCHAR(1)
	}
	if extended {
		response.Extended = true
		response.FileStatusFlags = ntCreateNoEAs | ntCreateNoSubstreams | ntCreateNoReparseTag
		response.MaximalAccessRights = treeConnectAllAccess
		if tree.Share.isReadOnly() || (attr.ReadOnly && !attr.IsDir) {
			response.MaximalAccessRights = treeConnectReadAccess
		}
		response.GuestMaximalAccessRights = conn.guestMaximalAccess(response.MaximalAccessRights)
	}

	if err := w.WriteResponse(response); err != nil {
		logger.Debugf("SMB1 server: failed to answer the open for %s: %v", conn.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// createActionFor reports what an open did, which a client uses to tell a create
// from an open of something that was already there.
func createActionFor(existed bool, flags OpenFlags) uint32 {
	switch {
	case !existed:
		return fileflags.FILE_CREATE
	case flags.Truncate:
		return fileflags.FILE_OVERWRITE
	}
	return fileflags.FILE_OPEN
}

// attributesFor renders a backend's view of an entry as the attribute bits a
// client expects.
//
// A regular file carries FILE_ATTRIBUTE_ARCHIVE, as Windows reports for
// essentially every file. The bit means "modified since the last backup"; no
// backend here records a backup and none can clear the bit, so set is the
// accurate value rather than a guess. Windows does not set it on directories and
// neither does this.
//
// FILE_ATTRIBUTE_NORMAL is not used: it is valid only when it stands alone
// ([MS-FSCC] 2.6), and with the archive bit on every file and the directory bit
// on every directory there is no entry left for it to describe.
func attributesFor(attr FileAttr) uint32 {
	attributes := uint32(0)
	if attr.IsDir {
		attributes |= fileflags.FILE_ATTRIBUTE_DIRECTORY
	} else {
		attributes |= fileflags.FILE_ATTRIBUTE_ARCHIVE
	}
	if attr.ReadOnly {
		attributes |= fileflags.FILE_ATTRIBUTE_READONLY
	}
	return attributes
}

// handleClose answers SMB_COM_CLOSE: it releases a handle, applying any pending
// delete-on-close.
func handleClose(conn *Connection, w ResponseWriter, req *message.Message) nt_status.NT_STATUS {
	request, ok := req.Command.(*commands.CloseRequest)
	if !ok {
		return nt_status.NT_STATUS_INVALID_SMB
	}

	open, status := conn.openFor(req, uint16(request.FID))
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}

	// A client may set the modification time as it closes. 0 and -1 both mean
	// "leave it alone", which is why the field cannot simply be applied.
	if request.LastTimeModified != 0 && request.LastTimeModified != 0xFFFFFFFF && open.Writable &&
		open.Tree != nil && open.Tree.Share.FS != nil {
		modified := time.Unix(int64(request.LastTimeModified), 0).UTC()
		if err := open.Tree.Share.FS.SetAttr(open.currentPath(), FileAttr{Modified: modified}, AttrMask{Modified: true}); err != nil {
			logger.Debugf("SMB1 server: could not set the modification time of %q: %v", open.currentPath(), err)
		}
	}

	if err := conn.closeOpen(uint16(request.FID)); err != nil {
		logger.Debugf("SMB1 server: closing FID 0x%04X for %s reported %v", uint16(request.FID), conn.Remote, err)
	}

	if err := w.WriteResponse(commands.NewCloseResponse()); err != nil {
		logger.Debugf("SMB1 server: failed to answer the close for %s: %v", conn.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// handleReadAndx answers SMB_COM_READ_ANDX.
//
// A read past the end of the file returns nothing rather than failing, and a read
// that reaches the end returns what there was: SMB reports a short count, so
// truncation is the normal answer rather than an error.
func handleReadAndx(conn *Connection, w ResponseWriter, req *message.Message) nt_status.NT_STATUS {
	request, ok := req.Command.(*commands.ReadAndxRequest)
	if !ok {
		return nt_status.NT_STATUS_INVALID_SMB
	}

	open, status := conn.openFor(req, uint16(request.FID))
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}
	if !open.Readable {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	if open.IsDirectory {
		return nt_status.NT_STATUS_FILE_IS_A_DIRECTORY
	}

	// The offset is 64-bit when the request carried the high word, which it does
	// only in the twelve-word form.
	offset := int64(uint64(request.Offset) | uint64(request.OffsetHigh)<<32)
	if offset < 0 {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}

	// Bounded by what the client asked for and by what the connection agreed a
	// message may carry, so a client cannot ask for a response it could not
	// receive.
	length := max(conn.readLimit(), 0)
	if want := readLengthOf(conn, open, request); uint64(want) < uint64(length) {
		length = int(want)
	}

	// A pipe handle is a stream of the answer a transaction produced, not a file:
	// there is nothing at an offset, and reading is how a client collects an
	// answer that did not fit in one response. An RPC client does exactly this
	// after STATUS_BUFFER_OVERFLOW, so refusing it strands the conversation.
	//
	// Checked before the lock table, because a pipe has no byte ranges to lock:
	// consulting the table for one would look up a pipe name among file paths and
	// answer a question nobody asked.
	if open.IsPipe {
		return conn.readPipeHandle(w, open, length)
	}

	if status := lockedAgainst(open, uint64(offset), uint64(length), false); status != nt_status.NT_STATUS_SUCCESS {
		logger.Debugf("SMB1 server: %s read %d bytes of %q at %d, which another handle has locked",
			conn.Remote, length, open.currentPath(), offset)
		return status
	}

	file, status := fileFor(open)
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}

	buffer := make([]byte, length)
	read, err := file.ReadAt(buffer, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		logger.Debugf("SMB1 server: reading %q for %s failed: %v", open.currentPath(), conn.Remote, err)
		return statusForFSError(err)
	}

	response := commands.NewReadAndxResponse()
	// The length and offset fields are derived from the data when the response is
	// marshalled, across DataLength and DataLengthHigh for a read of 0x10000
	// bytes or more ([MS-SMB] section 2.2.4.2.2). Setting them here as well would
	// be a second place for them to be wrong.
	response.Data = buffer[:read]

	if err := w.WriteResponse(response); err != nil {
		logger.Debugf("SMB1 server: failed to answer the read for %s: %v", conn.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// readResponseOverhead is the space a read response needs beyond its data: the
// 32-byte header, the parameter words and the byte count. Reserving it keeps a
// full-size read inside the negotiated buffer.
const readResponseOverhead = 64

// largeTransfersAgreed reports whether a capability that both sides have to set
// is in force on this connection.
//
// [MS-SMB] section 2.2.4.5.2.1 makes CAP_LARGE_READX and CAP_LARGE_WRITEX
// two-sided: the server advertises them in its negotiate response and the
// capability takes effect only when the client sets it in its session setup as
// well. A server that acted on its own advertisement alone would answer a client
// that never agreed with a message that client cannot receive.
func largeTransfersAgreed(conn *Connection, capability capabilities.Capabilities) bool {
	return serverCapabilities&capability != 0 && conn.ClientCapabilities&capability != 0
}

// readLimit is the largest read this connection may be answered with.
//
// Signing overrides the large-read capability entirely. [MS-SMB] section
// 2.2.4.5.2.1: "When signing is active on a connection, then clients MUST limit
// read lengths to the MaxBufferSize value negotiated by the server irrespective
// of the value of the CAP_LARGE_READX flag." A signed response is verified over
// the bytes as sent, so a client that sized its buffer to MaxBufferSize and
// received more would fail the signature rather than merely truncate.
func (c *Connection) readLimit() int {
	if c.SigningActive || !largeTransfersAgreed(c, capabilities.CAP_LARGE_READX) {
		return int(c.Server.config.MaxBufferSize) - readResponseOverhead
	}

	limit := c.Server.config.MaxLargeTransfer
	if limit <= 0 {
		limit = DefaultMaxLargeTransfer
	}
	return limit
}

// readLengthOf is how many bytes a read request asked for.
//
// Under CAP_LARGE_READX the Timeout field is overloaded: [MS-SMB] section
// 2.2.4.2.1 defines it as "a union of a 32-bit Timeout field and a 16-bit
// MaxCountHigh field", read as MaxCountHigh for a regular file and as Timeout for
// a named pipe or an I/O device. So the handle decides how the field is read, and
// treating a pipe's timeout as a length would ask the backend for gigabytes
// because the client asked it to wait a while.
func readLengthOf(conn *Connection, open *Open, request *commands.ReadAndxRequest) uint32 {
	length := uint32(request.MaxCountOfBytesToReturn)
	if open.IsPipe || !largeTransfersAgreed(conn, capabilities.CAP_LARGE_READX) {
		return length
	}

	// The union's second word is Reserved. MS-SMB 3.3.5.7 also excludes a
	// MaxCountHigh of 0xFFFF from the count, whatever the reserved word contains.
	high := uint32(request.Timeout) & 0xFFFF
	if high == 0xFFFF {
		return length
	}
	return high<<16 | length
}

// writeLengthOf is how many bytes a write request says it carries.
//
// Under CAP_LARGE_WRITEX the CIFS Reserved field becomes DataLengthHigh
// ([MS-SMB] section 2.2.4.3.1), which is the only way to describe a write above
// 0xFFFF bytes. Reading it when the capability was not agreed would turn a
// reserved field a client left non-zero into a length.
func writeLengthOf(conn *Connection, request *commands.WriteAndxRequest) int {
	declared := int(request.DataLength)
	if !largeTransfersAgreed(conn, capabilities.CAP_LARGE_WRITEX) {
		return declared
	}
	return int(request.DataLengthHigh())<<16 | declared
}

// readPipeHandle answers SMB_COM_READ_ANDX against a pipe handle, from the answer
// buffered on it.
//
// The request's offset is ignored, because a pipe has no addressable content: the
// buffer is consumed from the front, which is what makes repeated reads collect
// successive parts of one answer.
//
// A read with nothing buffered returns no data rather than an error. A client
// reads a pipe only after being told more remains, so an empty read means the
// answer is finished, and reporting an error for it would turn a completed
// exchange into a failed one.
//
// Parameters:
//   - w: where the response is written
//   - open: the pipe handle being read
//   - length: the most bytes the response may carry
//
// Returns:
//   - The status to report, which is success once the response is sent
func (c *Connection) readPipeHandle(w ResponseWriter, open *Open, length int) nt_status.NT_STATUS {
	chunk, messageContinues := open.drainPipeMessage(length)

	logger.Debugf("SMB1 server: read %d bytes of pipe %q for %s, message continues=%t, more held by the session=%t",
		len(chunk), open.currentPath(), c.Remote, messageContinues, open.pipeMore)

	response := commands.NewReadAndxResponse()
	response.Data = chunk

	// A read shorter than the message returns its first part with
	// STATUS_BUFFER_OVERFLOW, the warning a message-mode pipe gives; the status
	// travels with the data and the rest is read next.
	status := nt_status.NT_STATUS_SUCCESS
	if messageContinues {
		status = nt_status.NT_STATUS_BUFFER_OVERFLOW
	}
	if err := w.WriteResponseWithStatus(response, status); err != nil {
		logger.Debugf("SMB1 server: failed to answer the pipe read for %s: %v", c.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// writePipeHandle delivers a write on a pipe handle to the pipe's session as one
// message, and keeps the session's answer on the handle for the reads that
// collect it ([MS-CIFS] section 3.3.5.36 has a write on a named pipe "write to
// the pipe" rather than to an offset).
//
// A handle still holding an unread answer takes no new message, as with a
// transaction: the answer is what the client is owed first, and accepting more
// would let a client that never reads grow the buffer without limit.
//
// Each write is taken as a whole message, which for RPC is a whole PDU. A
// client that splits one PDU across several writes is not served: the first
// piece is answered with a fault and the next write finds that answer unread.
// impacket and Windows write one PDU per write.
//
// A zero-length write is a successful no-op; handing the session an empty
// message would read as a request for the rest of an answer.
//
// Parameters:
//   - w: where the response is written
//   - open: the pipe handle being written
//   - data: the message
//
// Returns:
//   - The status to report, which is success once the response is sent
func (c *Connection) writePipeHandle(w ResponseWriter, open *Open, data []byte) nt_status.NT_STATUS {
	session := open.pipeSession()
	if session == nil {
		return nt_status.NT_STATUS_INVALID_HANDLE
	}
	if len(data) == 0 {
		if err := w.WriteResponse(commands.NewWriteAndxResponse()); err != nil {
			logger.Debugf("SMB1 server: failed to answer the pipe write for %s: %v", c.Remote, err)
		}
		return nt_status.NT_STATUS_SUCCESS
	}
	if len(open.pipeOutput) > 0 || open.pipeMore {
		logger.Debugf("SMB1 server: %s wrote pipe %q with %d bytes of the previous answer unread, more held by the session=%t",
			c.Remote, open.currentPath(), len(open.pipeOutput), open.pipeMore)
		return nt_status.NT_STATUS_PIPE_BUSY
	}

	output, moreRemains, err := session.Transact(data, maxPipeAnswerSize)
	if err != nil {
		logger.Debugf("SMB1 server: pipe %q refused a write from %s: %v", open.currentPath(), c.Remote, err)
		return statusForPipeError(err)
	}
	open.pipeOutput = append(open.pipeOutput, output...)
	open.pipeMore = moreRemains
	logger.Debugf("SMB1 server: wrote %d bytes to pipe %q for %s, %d bytes of answer buffered, more remains=%t",
		len(data), open.currentPath(), c.Remote, len(output), moreRemains)

	response := commands.NewWriteAndxResponse()
	response.Count = types.USHORT(len(data) & 0xFFFF)
	response.CountHigh = types.USHORT(len(data) >> 16)
	if err := w.WriteResponse(response); err != nil {
		logger.Debugf("SMB1 server: failed to answer the pipe write for %s: %v", c.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// lockedAgainst reports whether a byte-range lock held by another handle refuses
// this access.
//
// A lock is only worth granting if it is honoured, so every read and write goes
// through here. The owning handle is never refused by its own lock; an exclusive
// lock refuses everyone else both ways, and a shared lock refuses only writes
// ([MS-CIFS] section 3.3.5.30).
//
// Parameters:
//   - open: the handle doing the access
//   - offset, length: the range being accessed
//   - writing: whether the access is a write
//
// Returns:
//   - NT_STATUS_SUCCESS when the access may proceed, otherwise the status to
//     report
func lockedAgainst(open *Open, offset, length uint64, writing bool) nt_status.NT_STATUS {
	if open == nil || open.Tree == nil || open.Tree.Share == nil || open.Tree.Share.locks == nil {
		return nt_status.NT_STATUS_SUCCESS
	}
	if open.Tree.Share.locks.Blocks(open.currentPath(), open, offset, length, writing) {
		return nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	}
	return nt_status.NT_STATUS_SUCCESS
}

// handleWriteAndx answers SMB_COM_WRITE_ANDX.
func handleWriteAndx(conn *Connection, w ResponseWriter, req *message.Message) nt_status.NT_STATUS {
	request, ok := req.Command.(*commands.WriteAndxRequest)
	if !ok {
		return nt_status.NT_STATUS_INVALID_SMB
	}

	open, status := conn.openFor(req, uint16(request.FID))
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}
	if !open.Writable {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	if open.IsDirectory {
		return nt_status.NT_STATUS_FILE_IS_A_DIRECTORY
	}

	offset := int64(uint64(request.Offset) | uint64(request.OffsetHigh)<<32)
	if offset < 0 {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}

	// The declared length governs, but never past what actually arrived: the two
	// disagreeing is a malformed request, not licence to read past the buffer.
	data := []byte(request.Data)
	if declared := writeLengthOf(conn, request); declared < len(data) {
		data = data[:declared]
	}

	// A write to a pipe handle is a message to the pipe's handler. Clients that
	// do not use TRANS_TRANSACT_NMPIPE, such as impacket, write each RPC PDU
	// this way and collect the answer with reads. Checked before the lock table
	// for the same reason the read path is: a pipe has no byte ranges.
	if open.IsPipe {
		return conn.writePipeHandle(w, open, data)
	}

	if status := lockedAgainst(open, uint64(offset), uint64(len(data)), true); status != nt_status.NT_STATUS_SUCCESS {
		logger.Debugf("SMB1 server: %s wrote %d bytes of %q at %d, which another handle has locked",
			conn.Remote, len(data), open.currentPath(), offset)
		return status
	}

	file, status := fileFor(open)
	if status != nt_status.NT_STATUS_SUCCESS {
		return status
	}

	// The break goes out before the bytes land. A client holding a level II
	// oplock is caching reads on the promise that nothing is writing, and telling
	// it afterwards would leave a window in which it could serve data this write
	// has already replaced.
	conn.breakOplocksOn(open.Tree.Share, open.currentPath(), open)

	written, err := file.WriteAt(data, offset)
	if err != nil {
		logger.Debugf("SMB1 server: writing %q for %s failed: %v", open.currentPath(), conn.Remote, err)
		return statusForFSError(err)
	}

	// WritethroughMode asks for the write to be committed before the response.
	if uint16(request.WriteMode)&writeThroughMode != 0 {
		if err := file.Sync(); err != nil {
			logger.Debugf("SMB1 server: syncing %q for %s failed: %v", open.currentPath(), conn.Remote, err)
			return statusForFSError(err)
		}
	}

	response := commands.NewWriteAndxResponse()
	// Count is 16 bits, so a write of 0x10000 bytes or more reports what it wrote
	// across Count and CountHigh ([MS-SMB] section 2.2.4.3.2). Reporting only the
	// low word would tell the client that a 64 KiB write wrote nothing, and a
	// client that retried from there would write the same bytes twice.
	response.Count = types.USHORT(written & 0xFFFF)
	response.CountHigh = types.USHORT(written >> 16)

	if err := w.WriteResponse(response); err != nil {
		logger.Debugf("SMB1 server: failed to answer the write for %s: %v", conn.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// writeThroughMode is the WriteMode bit asking for the write to reach storage
// before the response ([MS-CIFS] 2.2.4.43.1).
const writeThroughMode = 0x0001

// handleFlush answers SMB_COM_FLUSH: it commits one handle, or every handle on
// the tree when the FID is the 0xFFFF wildcard.
func handleFlush(conn *Connection, w ResponseWriter, req *message.Message) nt_status.NT_STATUS {
	request, ok := req.Command.(*commands.FlushRequest)
	if !ok {
		return nt_status.NT_STATUS_INVALID_SMB
	}

	if uint16(request.FID) == 0xFFFF {
		tree, status := conn.treeFor(req)
		if status != nt_status.NT_STATUS_SUCCESS {
			return status
		}
		for _, open := range conn.opens {
			if open.Tree == tree && open.File != nil {
				if err := open.File.Sync(); err != nil {
					logger.Debugf("SMB1 server: syncing %q failed: %v", open.currentPath(), err)
				}
			}
		}
	} else {
		open, status := conn.openFor(req, uint16(request.FID))
		if status != nt_status.NT_STATUS_SUCCESS {
			return status
		}
		if open.File != nil {
			if err := open.File.Sync(); err != nil {
				return statusForFSError(err)
			}
		}
	}

	if err := w.WriteResponse(commands.NewFlushResponse()); err != nil {
		logger.Debugf("SMB1 server: failed to answer the flush for %s: %v", conn.Remote, err)
	}
	return nt_status.NT_STATUS_SUCCESS
}

// fileFor returns the backend handle a data command acts through, or the status
// that says why there is none.
//
// A handle does not always have a file behind it. A pipe handle has a handler
// instead, and a directory handle may have nothing at all — a backend is entitled
// to decline to open a directory, since a directory handle is only ever used to
// query. Reaching either through a read or a write is not a caller's mistake to be
// answered with a crash: the client picks the FID, so both are reachable by anyone
// who can open a pipe or a directory, and both have to produce a status.
func fileFor(open *Open) (File, nt_status.NT_STATUS) {
	switch {
	case open.IsPipe:
		// A pipe handle has a handler behind it rather than a file. Reading and
		// writing one with READ_ANDX and WRITE_ANDX are served by readPipeHandle
		// and writePipeHandle before reaching here; the other read and write
		// commands are refused.
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	case open.File == nil:
		// What a read or a write on a directory is answered with.
		return nil, nt_status.NT_STATUS_INVALID_DEVICE_REQUEST
	}
	return open.File, nt_status.NT_STATUS_SUCCESS
}
