package client

import (
	"fmt"
	"strings"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// ntStatusEndOfFile (STATUS_END_OF_FILE) is returned by a READ when the requested
// offset is at or past the end of the file.
const ntStatusEndOfFile = 0xC0000011

// CreateFile opens or creates a file (or pipe) on the currently connected tree
// and returns the server-assigned FileId. It requests no oplock.
//
// The path is relative to the share root; a leading backslash is stripped (an
// SMB2 CREATE name is share-relative). Wire: SMB2 CREATE.
func (c *Client) CreateFile(path string, desiredAccess, shareAccess, createDisposition, createOptions uint32) (types.SMB2_FILEID, error) {
	fileId, _, err := c.createFile(path, desiredAccess, shareAccess, createDisposition, createOptions, 0, commands.SMB2_OPLOCK_LEVEL_NONE)
	return fileId, err
}

// CreateFileWithAttributes is CreateFile with the FileAttributes of the CREATE
// request (fileflags FILE_ATTRIBUTE_*), which the server applies to a file the
// request creates or overwrites. Zero sends FILE_ATTRIBUTE_NORMAL, as CreateFile
// does.
func (c *Client) CreateFileWithAttributes(path string, desiredAccess, shareAccess, createDisposition, createOptions, fileAttributes uint32) (types.SMB2_FILEID, error) {
	fileId, _, err := c.createFile(path, desiredAccess, shareAccess, createDisposition, createOptions, fileAttributes, commands.SMB2_OPLOCK_LEVEL_NONE)
	return fileId, err
}

// CreateFileWithOplock opens or creates a file like CreateFile but also requests
// an oplock (one of commands.SMB2_OPLOCK_LEVEL_*) and returns the oplock level the
// server granted. When the server later needs to break that oplock — because
// another client opens the same file — it sends an OPLOCK_BREAK notification; the
// caller observes it with WaitOplockBreak and replies with AcknowledgeOplockBreak.
func (c *Client) CreateFileWithOplock(path string, desiredAccess, shareAccess, createDisposition, createOptions uint32, requestedOplock uint8) (types.SMB2_FILEID, uint8, error) {
	return c.createFile(path, desiredAccess, shareAccess, createDisposition, createOptions, 0, requestedOplock)
}

// createFile performs an SMB2 CREATE and returns the FileId and the granted oplock
// level. A zero fileAttributes sends FILE_ATTRIBUTE_NORMAL.
func (c *Client) createFile(path string, desiredAccess, shareAccess, createDisposition, createOptions, fileAttributes uint32, requestedOplock uint8) (types.SMB2_FILEID, uint8, error) {
	var fileId types.SMB2_FILEID
	if c.Session == nil || c.Session.TreeId == 0 {
		return fileId, 0, fmt.Errorf("no tree connect established")
	}

	req := commands.NewCreateRequest()
	req.RequestedOplockLevel = types.UCHAR(requestedOplock)
	req.DesiredAccess = desiredAccess
	req.ShareAccess = shareAccess
	req.CreateDisposition = createDisposition
	req.CreateOptions = createOptions
	// Impersonation (2): give the server a static snapshot of the client's context.
	req.ImpersonationLevel = 0x00000002
	// FILE_ATTRIBUTE_NORMAL unless the caller asked for attributes; it is only
	// valid alone, and a zero value is not a request for no attributes.
	if fileAttributes == 0 {
		fileAttributes = 0x00000080
	}
	req.FileAttributes = fileAttributes
	req.Name = strings.TrimPrefix(path, "\\")

	response, err := c.sendReceive(c.newRequest(req), "Create")
	if err != nil {
		return fileId, 0, err
	}
	if status := statusFromResponse(response); status != 0x00000000 {
		return fileId, 0, &nt_status.StatusError{
			Code:    nt_status.NT_STATUS(status),
			Message: fmt.Sprintf("create %q failed: %s", path, formatNTStatus(status)),
		}
	}

	createResponse, ok := response.Command.(*commands.CreateResponse)
	if !ok {
		return fileId, 0, fmt.Errorf("unexpected create response command: %T", response.Command)
	}
	return createResponse.FileId, uint8(createResponse.OplockLevel), nil
}

// CloseFile closes an open identified by FileId. Wire: SMB2 CLOSE.
func (c *Client) CloseFile(fileId types.SMB2_FILEID) error {
	if c.Session == nil {
		return fmt.Errorf("no session established")
	}

	req := commands.NewCloseRequest()
	req.FileId = fileId

	response, err := c.sendReceive(c.newRequest(req), "Close")
	if err != nil {
		return err
	}
	if status := statusFromResponse(response); status != 0x00000000 {
		return fmt.Errorf("close failed: %s", formatNTStatus(status))
	}
	return nil
}

// ReadFile reads up to length bytes from the open at the given offset. A read at
// or past end-of-file returns an empty slice and no error. Wire: SMB2 READ.
func (c *Client) ReadFile(fileId types.SMB2_FILEID, offset uint64, length uint32) ([]byte, error) {
	if c.Session == nil {
		return nil, fmt.Errorf("no session established")
	}

	// A single READ is bounded by the negotiated MaxReadSize; satisfy a larger
	// request by issuing successive reads until length bytes are read or the file
	// ends. A request within MaxReadSize is a single read, as before.
	maxRead := c.Connection.Server.MaxReadSize
	if maxRead == 0 {
		maxRead = 65536
	}

	out := make([]byte, 0, length)
	remaining := length
	pos := offset
	for remaining > 0 {
		chunk := remaining
		// Recomputed per chunk: the credit window grows as responses arrive, and a
		// chunk may not exceed what the credits on hand can pay for.
		if budget := c.maxPayloadForRequest(maxRead); chunk > budget {
			chunk = budget
		}
		data, eof, overflow, err := c.readChunk(fileId, pos, chunk)
		if err != nil {
			return nil, err
		}
		n := uint32(len(data))
		if n > remaining {
			return nil, fmt.Errorf("read returned %d bytes, more than the %d remaining", n, remaining)
		}
		out = append(out, data...)
		// Stop at end-of-file or a short read (the server returned less than was
		// asked for, which for a pipe is one message and for a file is the tail).
		// A pipe message larger than the read also ends it: the data returned is
		// the start of that message, and the caller reads the rest.
		if eof || overflow || n == 0 || n < chunk {
			break
		}
		pos += uint64(n)
		remaining -= n
	}
	return out, nil
}

// readChunk performs a single SMB2 READ of up to length bytes at offset. eof is
// true when the server reports end-of-file (STATUS_END_OF_FILE). overflow is true
// when the server reports STATUS_BUFFER_OVERFLOW: a named-pipe message longer
// than length, of which data holds the part that fit (MS-SMB2 3.3.5.12); it is a
// warning that comes with valid data, not a failure.
func (c *Client) readChunk(fileId types.SMB2_FILEID, offset uint64, length uint32) (data []byte, eof, overflow bool, err error) {
	req := commands.NewReadRequest()
	req.FileId = fileId
	req.Offset = offset
	req.Length = length

	response, err := c.sendReceive(c.newRequest(req), "Read")
	if err != nil {
		return nil, false, false, err
	}
	status := statusFromResponse(response)
	if status != 0x00000000 && status != ntStatusBufferOverflow {
		if status == ntStatusEndOfFile {
			return nil, true, false, nil
		}
		return nil, false, false, fmt.Errorf("read failed: %s", formatNTStatus(status))
	}

	readResponse, ok := response.Command.(*commands.ReadResponse)
	if !ok {
		return nil, false, false, fmt.Errorf("unexpected read response command: %T", response.Command)
	}
	return readResponse.Data, false, status == ntStatusBufferOverflow, nil
}

// WriteFile writes data to the open at the given offset and returns the number of
// bytes written. Wire: SMB2 WRITE.
func (c *Client) WriteFile(fileId types.SMB2_FILEID, offset uint64, data []byte) (uint32, error) {
	if c.Session == nil {
		return 0, fmt.Errorf("no session established")
	}

	// A single WRITE is bounded by the negotiated MaxWriteSize; split a larger
	// payload across successive writes. A payload within MaxWriteSize is a single
	// write, as before.
	maxWrite := c.Connection.Server.MaxWriteSize
	if maxWrite == 0 {
		maxWrite = 65536
	}

	var total uint32
	pos := offset
	for len(data) > 0 {
		n := uint32(len(data))
		if budget := c.maxPayloadForRequest(maxWrite); n > budget {
			n = budget
		}
		written, err := c.writeChunk(fileId, pos, data[:n])
		if err != nil {
			return total, err
		}
		// The server-reported count is untrusted: a value larger than the chunk
		// submitted would slice data out of range below. Clamp it to the bytes
		// actually sent and reject the response as malformed.
		if written > n {
			return total, fmt.Errorf("write reported %d bytes written, more than the %d submitted", written, n)
		}
		total += written
		pos += uint64(written)
		data = data[written:]
		if written == 0 {
			break
		}
	}
	return total, nil
}

// writeChunk performs a single SMB2 WRITE of data at offset and returns the
// number of bytes the server accepted.
func (c *Client) writeChunk(fileId types.SMB2_FILEID, offset uint64, data []byte) (uint32, error) {
	req := commands.NewWriteRequest()
	req.FileId = fileId
	req.Offset = offset
	req.Data = data

	response, err := c.sendReceive(c.newRequest(req), "Write")
	if err != nil {
		return 0, err
	}
	if status := statusFromResponse(response); status != 0x00000000 {
		return 0, fmt.Errorf("write failed: %s", formatNTStatus(status))
	}

	writeResponse, ok := response.Command.(*commands.WriteResponse)
	if !ok {
		return 0, fmt.Errorf("unexpected write response command: %T", response.Command)
	}
	return writeResponse.Count, nil
}
