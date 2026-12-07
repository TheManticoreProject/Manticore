package client

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// writeAndxOverhead is the space a WriteAndx request needs beyond its data: the
// SMB header, the 28-byte parameter words of the 64-bit-offset form with their
// WordCount, the ByteCount and the pad byte. Reserving it keeps a chunk inside
// the negotiated buffer at any offset.
const writeAndxOverhead = header.SMB_HEADER_SIZE + 1 + 28 + 2 + 1

// FID is an opaque file handle returned by the server for an open file or directory.
type FID uint16

// The NT access mask, share access, create disposition, and create option values
// that callers pass to OpenFile live in windows/fileflags.

// FileIODebug, when true, dumps the raw bytes of file-I/O requests and responses
// to stdout. It is a coarse diagnostic aid until a structured logger is wired in.
var FileIODebug bool

func fileIODump(label string, data []byte) {
	if FileIODebug {
		fmt.Printf("[debug] %s (%d bytes)\n%s\n", label, len(data), hex.Dump(data))
	}
}

// useUnicode reports whether names must be carried as UTF-16LE, which is so
// whenever the server advertised CAP_UNICODE in its NEGOTIATE response.
func (c *Client) useUnicode() bool {
	if c.Connection == nil || c.Connection.Server == nil {
		return false
	}
	return c.Connection.Server.Capabilities&capabilities.CAP_UNICODE == capabilities.CAP_UNICODE
}

// postAuthenticationFlags2 returns the dialect features negotiated with the
// server that every tree and file request must continue to advertise.
func (c *Client) postAuthenticationFlags2() flags2.Flags2 {
	result := flags2.Flags2(flags2.FLAGS2_NT_STATUS_ERROR_CODES | flags2.FLAGS2_LONG_NAMES_ALLOWED)
	if c.useUnicode() {
		result |= flags2.FLAGS2_UNICODE
	}
	if c.Connection != nil && c.Connection.Server != nil &&
		c.Connection.Server.Capabilities&capabilities.CAP_EXTENDED_SECURITY != 0 {
		result |= flags2.FLAGS2_EXTENDED_SECURITY
	}
	return result
}

// newFileIOMessage builds a message pre-populated with the header fields common to
// every file-I/O command issued on the currently selected tree/session.
func (c *Client) newFileIOMessage(command codes.CommandCode) *message.Message {
	msg := message.NewMessage()
	msg.Header.Command = command
	msg.Header.Flags = flags.Flags(flags.FLAGS_CANONICALIZED_PATHS | flags.FLAGS_CASE_INSENSITIVE)
	msg.Header.Flags2 = c.postAuthenticationFlags2()
	msg.Header.SetPID(clientProcessID)
	msg.Header.MID = c.Connection.nextMID()
	msg.Header.TID = c.Session.TreeID
	msg.Header.UID = c.Session.SessionUID
	return msg
}

// sendReceive marshals msg, sends it on the transport, and returns both the parsed
// response message and the raw response bytes (the raw bytes are needed by callers
// that index into the message by an absolute offset, e.g. ReadAndx DataOffset).
// A message without SMB_FLAGS_REPLY is rejected: it is decoded as a request, not
// as the response the caller expects.
func (c *Client) sendReceive(msg *message.Message, label string) (*message.Message, []byte, error) {
	marshalled, err := msg.Marshal()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal %s: %v", label, err)
	}

	// Sign the request in place when message signing is active for this connection.
	responseSeq, _ := c.signOutgoing(marshalled)

	fileIODump(label+" request", marshalled)

	if _, err = c.Transport.Send(marshalled); err != nil {
		return nil, nil, fmt.Errorf("failed to send %s: %v", label, err)
	}

	raw, err := c.Transport.Receive()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to receive %s response: %v", label, err)
	}
	fileIODump(label+" response", raw)

	if err = c.verifyIncoming(raw, responseSeq); err != nil {
		return nil, nil, fmt.Errorf("%s: %v", label, err)
	}

	response := message.NewMessage()
	if err = response.Unmarshal(raw); err != nil {
		return nil, nil, fmt.Errorf("failed to unmarshal %s response: %v", label, err)
	}

	if !response.Header.IsResponse() {
		return nil, nil, fmt.Errorf("%s: server reply lacks SMB_FLAGS_REPLY", label)
	}

	return response, raw, nil
}

// OpenFile opens (or creates) a file on the currently connected tree and returns
// the server-assigned FID.
//
// Wire: NtCreateAndxRequest / NtCreateAndxResponse.
func (c *Client) OpenFile(path string, desiredAccess, shareAccess, createDisp, createOptions uint32) (FID, error) {
	return c.OpenFileWithAttributes(path, desiredAccess, shareAccess, createDisp, createOptions, 0)
}

// OpenFileWithAttributes is OpenFile with the ExtFileAttributes of the
// NT_CREATE_ANDX request (fileflags FILE_ATTRIBUTE_*), which the server applies
// to a file the request creates or overwrites. Zero sends FILE_ATTRIBUTE_NORMAL,
// as OpenFile does.
func (c *Client) OpenFileWithAttributes(path string, desiredAccess, shareAccess, createDisp, createOptions, fileAttributes uint32) (FID, error) {
	if c.Session == nil {
		return 0, fmt.Errorf("no session established")
	}

	// NtCreate FileName is relative to the share root (the TID) and uses backslash separators.
	smbPath := path
	if len(smbPath) == 0 || smbPath[0] != '\\' {
		smbPath = "\\" + smbPath
	}

	msg := c.newFileIOMessage(codes.SMB_COM_NT_CREATE_ANDX)

	cmd := commands.NewNtCreateAndxRequest()
	cmd.DesiredAccess = types.ULONG(desiredAccess)
	cmd.ShareAccess = types.ULONG(shareAccess)
	cmd.CreateDisposition = types.ULONG(createDisp)
	cmd.CreateOptions = types.ULONG(createOptions)
	// SEC_IMPERSONATE (2): give the server a static snapshot of the client's security context.
	cmd.ImpersonationLevel = types.ULONG(0x00000002)
	// FILE_ATTRIBUTE_NORMAL unless the caller asked for attributes.
	if fileAttributes == 0 {
		fileAttributes = 0x00000080
	}
	cmd.ExtFileAttributes = types.SMB_EXT_FILE_ATTR(fileAttributes)
	if err := cmd.FileName.SetStringWithEncoding(smbPath, c.useUnicode()); err != nil {
		return 0, fmt.Errorf("failed to set file name: %v", err)
	}
	// NameLength counts the bytes the name occupies on the wire, which is twice
	// the character count once the name is UTF-16LE.
	cmd.NameLength = types.USHORT(len(cmd.FileName.Buffer))

	msg.AddCommand(cmd)

	response, _, err := c.sendReceive(msg, "NtCreateAndx")
	if err != nil {
		return 0, err
	}

	if response.Header.Status != 0x00000000 {
		detail := fmt.Sprintf("NtCreateAndx failed: 0x%08x", response.Header.Status)
		if !response.Header.Flags2.IsNTStatusErrorCodes() {
			return 0, errors.New(detail)
		}
		return 0, &nt_status.StatusError{
			Code:    nt_status.NT_STATUS(response.Header.Status),
			Message: detail,
		}
	}

	createResponse, ok := response.Command.(*commands.NtCreateAndxResponse)
	if !ok {
		return 0, fmt.Errorf("unexpected response command: 0x%02x", response.Header.Command)
	}

	return FID(createResponse.FID), nil
}

// CloseFile releases an open FID on the server.
//
// Wire: CloseRequest / CloseResponse.
func (c *Client) CloseFile(fid FID) error {
	if c.Session == nil {
		return fmt.Errorf("no session established")
	}

	msg := c.newFileIOMessage(codes.SMB_COM_CLOSE)

	cmd := commands.NewCloseRequest()
	cmd.FID = types.USHORT(fid)
	// LastTimeModified left at zero: the server uses its own default and does not
	// apply an explicit modification time on close.

	msg.AddCommand(cmd)

	response, _, err := c.sendReceive(msg, "Close")
	if err != nil {
		return err
	}

	if response.Header.Status != 0x00000000 {
		return fmt.Errorf("Close failed: 0x%08x", response.Header.Status)
	}

	return nil
}

// ReadFile reads up to maxLen bytes starting at offset from the file referenced by
// fid. It issues as many ReadAndx requests as required, stopping at maxLen, at
// end of file, or at a named-pipe message longer than the read
// (STATUS_BUFFER_OVERFLOW), whose first part it returns without an error.
//
// Wire: ReadAndxRequest / ReadAndxResponse.
func (c *Client) ReadFile(fid FID, offset uint64, maxLen uint32) ([]byte, error) {
	if c.Session == nil {
		return nil, fmt.Errorf("no session established")
	}

	// Bound each read by what the server will accept in a single response. Leave room
	// for the SMB header and the ReadAndx parameter/data framing.
	regularChunkSize := uint32(0xFF00)
	server := c.Connection.Server
	if server != nil && server.MaxBufferSize > 0 {
		if budget := server.MaxBufferSize; budget < regularChunkSize+512 {
			if budget <= 512 {
				return nil, fmt.Errorf("negotiated MaxBufferSize (%d) too small to read", budget)
			}
			regularChunkSize = budget - 512
		}
	}
	chunkSize := regularChunkSize
	if server != nil && server.Capabilities&capabilities.CAP_LARGE_READX != 0 && !c.Connection.IsSigningActive {
		// Session setup echoes the advertised capability. Limit oversized reads
		// to disk trees so pipe reads keep their message and timeout semantics.
		tree, _ := c.Connection.TreeConnectTable[c.Session.TreeID].(*commands.TreeConnectAndxResponse)
		if tree != nil && bytes.HasPrefix(tree.Service, []byte("A:\x00")) {
			// Use the 60 KiB buffer documented in MS-CIFS Appendix A, note 92.
			chunkSize = max(chunkSize, 0xF000-512)
		}
	}

	result := make([]byte, 0, maxLen)

	for uint32(len(result)) < maxLen {
		want := maxLen - uint32(len(result))
		if want > chunkSize {
			want = chunkSize
		}

		msg := c.newFileIOMessage(codes.SMB_COM_READ_ANDX)

		absOffset := offset + uint64(len(result))

		cmd := commands.NewReadAndxRequest()
		cmd.FID = types.USHORT(fid)
		cmd.Offset = types.ULONG(uint32(absOffset))
		// MS-CIFS 2.2.4.42 prefers the 64-bit form with the NT LAN Manager dialect.
		cmd.Use64BitOffset = c.Connection.SelectedDialect == dialects.DIALECT_NT_LM_0_12
		cmd.OffsetHigh = types.ULONG(uint32(absOffset >> 32))
		cmd.MaxCountOfBytesToReturn = types.USHORT(want)
		cmd.MinCountOfBytesToReturn = types.USHORT(0)
		cmd.Timeout = types.ULONG(0)
		cmd.Remaining = types.USHORT(0)

		msg.AddCommand(cmd)

		response, raw, err := c.sendReceive(msg, "ReadAndx")
		if err != nil {
			return result, err
		}

		// STATUS_BUFFER_OVERFLOW on a message-mode named pipe is a warning that
		// comes with data: the message is longer than the read, the response holds
		// its first part, and the rest stays in the pipe for the next read.
		overflow := uint32(response.Header.Status) == uint32(nt_status.NT_STATUS_BUFFER_OVERFLOW)
		if response.Header.Status != 0x00000000 && !overflow {
			return result, fmt.Errorf("ReadAndx failed: 0x%08x", response.Header.Status)
		}

		readResponse, ok := response.Command.(*commands.ReadAndxResponse)
		if !ok {
			return result, fmt.Errorf("unexpected response command: 0x%02x", response.Header.Command)
		}

		// The length spans two words. [MS-SMB] section 2.2.4.2.2 has a read of
		// 0x10000 bytes or more put its low half in DataLength and its high half in
		// DataLengthHigh, so reading DataLength alone decodes a 64 KiB response as
		// zero bytes — which the loop below treats as end of file, silently
		// truncating the read.
		//
		// The words are combined as a uint32 and bounded in uint64: shifted in an
		// int, DataLengthHigh 0x8000 is negative on a 32-bit build.
		wireDataLen := uint32(readResponse.DataLengthHigh)<<16 | uint32(readResponse.DataLength)
		dataOff := int(readResponse.DataOffset)
		if wireDataLen == 0 {
			// End of file reached.
			break
		}
		if uint64(dataOff)+uint64(wireDataLen) > uint64(len(raw)) {
			return result, fmt.Errorf("ReadAndx data window [%d:%d] out of bounds (response is %d bytes)", dataOff, uint64(dataOff)+uint64(wireDataLen), len(raw))
		}
		dataLen := int(wireDataLen)

		result = append(result, raw[dataOff:dataOff+dataLen]...)

		if uint32(dataLen) < want || overflow {
			if overflow || uint32(dataLen) < regularChunkSize {
				break
			}
			// A peer can cap an oversized disk read below the requested length.
			// Continue with the ordinary budget before treating a short read as EOF.
			chunkSize = regularChunkSize
		}
	}

	return result, nil
}

// WriteFile writes data to the file referenced by fid starting at offset and
// returns the total number of bytes written. It issues as many WriteAndx requests
// as required, bounding each one so the request message stays within the negotiated
// MaxBufferSize.
//
// Wire: WriteAndxRequest / WriteAndxResponse.
func (c *Client) WriteFile(fid FID, offset uint64, data []byte) (int, error) {
	if c.Session == nil {
		return 0, fmt.Errorf("no session established")
	}

	// Each request carries: SMB header + WriteAndx parameters + Pad + Data. Keep the
	// whole message within the negotiated buffer by reserving the fixed overhead.
	chunkSize := 0xFF00
	if c.Connection.Server != nil && c.Connection.Server.MaxBufferSize > 0 {
		budget := int(c.Connection.Server.MaxBufferSize) - writeAndxOverhead
		if budget <= 0 {
			return 0, fmt.Errorf("negotiated MaxBufferSize (%d) too small to write", c.Connection.Server.MaxBufferSize)
		}
		if budget < chunkSize {
			chunkSize = budget
		}
	}

	written := 0
	for written < len(data) {
		end := written + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[written:end]

		msg := c.newFileIOMessage(codes.SMB_COM_WRITE_ANDX)

		absOffset := offset + uint64(written)

		cmd := commands.NewWriteAndxRequest()
		cmd.FID = types.USHORT(fid)
		cmd.Offset = types.ULONG(uint32(absOffset))
		// MS-CIFS 2.2.4.43 prefers the 64-bit form with the NT LAN Manager dialect.
		cmd.Use64BitOffset = c.Connection.SelectedDialect == dialects.DIALECT_NT_LM_0_12
		cmd.OffsetHigh = types.ULONG(uint32(absOffset >> 32))
		cmd.Timeout = types.ULONG(0)
		cmd.WriteMode = types.USHORT(0)
		cmd.Remaining = types.USHORT(0)
		// DataLength, DataLengthHigh and DataOffset are derived from the data when
		// the request is marshalled. Setting them here as well would mean keeping a
		// copy of the command's own wire layout in the client, which is where the
		// two would eventually disagree.
		cmd.Pad = types.UCHAR(0)
		cmd.Data = []types.UCHAR(chunk)

		msg.AddCommand(cmd)

		response, _, err := c.sendReceive(msg, "WriteAndx")
		if err != nil {
			return written, err
		}

		if response.Header.Status != 0x00000000 {
			return written, fmt.Errorf("WriteAndx failed: 0x%08x", response.Header.Status)
		}

		writeResponse, ok := response.Command.(*commands.WriteAndxResponse)
		if !ok {
			return written, fmt.Errorf("unexpected response command: 0x%02x", response.Header.Command)
		}

		n := int(writeResponse.Count)
		if n <= 0 {
			return written, fmt.Errorf("server accepted 0 bytes of a %d-byte write", len(chunk))
		}

		written += n
	}

	return written, nil
}
