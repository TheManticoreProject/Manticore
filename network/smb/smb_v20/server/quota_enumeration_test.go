package server_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

type quotaTestFS struct {
	smb1.FileSystem
	query func(file smb1.File, list, start []byte, single, restart bool, output []byte) (int, nt_status.NT_STATUS)
}

func (fs quotaTestFS) QueryVolumeQuota(file smb1.File, list, start []byte, single, restart bool, output []byte) (int, nt_status.NT_STATUS) {
	return fs.query(file, list, start, single, restart, output)
}

func quotaRequest(single, restart byte, list, start []byte, offset uint32) []byte {
	input := make([]byte, 16)
	input[0], input[1] = single, restart
	binary.LittleEndian.PutUint32(input[4:8], uint32(len(list)))
	binary.LittleEndian.PutUint32(input[8:12], uint32(len(start)))
	binary.LittleEndian.PutUint32(input[12:16], offset)
	if list != nil {
		return append(input, list...)
	}
	if start != nil {
		input = append(input, make([]byte, offset)...)
	}
	return append(input, start...)
}

func quotaEntryBytes(sid []byte, used uint64) []byte {
	record := make([]byte, 40)
	binary.LittleEndian.PutUint32(record[4:], uint32(len(sid)))
	binary.LittleEndian.PutUint64(record[16:], used)
	return append(record, sid...)
}

func quotaTestReply(t *testing.T, c *client.Client, file types.SMB2_FILEID, size uint32, input []byte) *message.Message {
	t.Helper()
	req := commands.NewQueryInfoRequest()
	req.InfoType = commands.SMB2_0_INFO_QUOTA
	req.FileId = file
	req.OutputBufferLength = size
	req.Input = input
	query := c.NewRequest(req)
	// Deliberately use one credit even when the requested size needs more.
	query.Header.CreditCharge = 1
	replies, err := c.SendUnrelatedCompound([]*message.Message{query, c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	return replies[0]
}

func TestQuotaEnumerationOnDiskOpen(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	sid := []byte{1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0}
	first := quotaEntryBytes(sid, 1234)
	second := quotaEntryBytes(sid, 5678)
	unknown := quotaEntryBytes(sid, 0)
	list := binary.LittleEndian.AppendUint32(make([]byte, 4), uint32(len(sid)))
	list = append(list, sid...)
	withPadding := append(append([]byte(nil), list...), 1, 2, 3)
	cursors := make(map[smb1.File]int)
	backend := quotaTestFS{FileSystem: memory}
	backend.query = func(file smb1.File, gotList, start []byte, single, restart bool, output []byte) (int, nt_status.NT_STATUS) {
		if file == nil {
			t.Error("provider received no held open")
			return 0, nt_status.NT_STATUS_FILE_CLOSED
		}
		if len(gotList) != 0 {
			if !bytes.Equal(gotList, list) || len(start) != 0 || !single || restart {
				t.Error("explicit list must use only its entries and the ReturnSingle flag")
			}
			return copy(output, unknown), nt_status.NT_STATUS_SUCCESS
		}
		if len(start) != 0 {
			if !bytes.Equal(start, sid) || restart || single {
				t.Error("StartSid must use the exact SID and ignore RestartScan")
			}
			cursors[file] = 2
			return copy(output, second), nt_status.NT_STATUS_SUCCESS
		}
		position, seen := cursors[file]
		if !seen && !restart {
			t.Error("initial index scan must start at the beginning")
		}
		if restart {
			position = 0
		}
		if position >= 2 {
			return 0, nt_status.NT_STATUS_NO_MORE_ENTRIES
		}
		record := [][]byte{first, second}[position]
		if len(output) < len(record) {
			return 0, nt_status.NT_STATUS_BUFFER_TOO_SMALL
		}
		cursors[file] = position + 1
		return copy(output, record), nt_status.NT_STATUS_SUCCESS
	}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: backend})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	held := func() types.SMB2_FILEID {
		t.Helper()
		file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.CloseFile(file) })
		return file
	}
	f1, f2 := held(), held()
	recorder := &securityReplyRecorder{Transport: c.Transport}
	c.Transport = recorder
	check := func(name string, file types.SMB2_FILEID, size uint32, input []byte, wantStatus nt_status.NT_STATUS, want []byte) {
		t.Helper()
		reply := quotaTestReply(t, c, file, size, input)
		if got := nt_status.NT_STATUS(reply.Header.Status); got != wantStatus {
			t.Errorf("%s status %s, want %s", name, got, wantStatus)
			return
		}
		switch wantStatus {
		case nt_status.NT_STATUS_SUCCESS:
			if response, ok := reply.Command.(*commands.QueryInfoResponse); !ok || !bytes.Equal(response.OutputBuffer, want) {
				t.Errorf("%s response = %v, want %x", name, reply.Command, want)
			}
		case nt_status.NT_STATUS_NO_MORE_ENTRIES, nt_status.NT_STATUS_BUFFER_TOO_SMALL:
			body := recorder.frame[header.SMB2_HEADER_SIZE:]
			if !bytes.Equal(body[:9], []byte{9, 0, 0, 0, 0, 0, 0, 0, 0}) {
				t.Errorf("%s response body = %x, want empty 9-byte structure", name, body[:9])
			}
		}
	}
	ok := nt_status.NT_STATUS_SUCCESS
	short := nt_status.NT_STATUS_BUFFER_TOO_SMALL
	more := nt_status.NT_STATUS_NO_MORE_ENTRIES
	resume := quotaRequest(1, 0, nil, nil, 0)
	restart := quotaRequest(1, 1, nil, nil, 0)
	explicit := quotaRequest(255, 255, withPadding, sid, 1)
	check("zero buffer", f1, 0, resume, short, nil)
	check("cannot hold one record", f1, 51, resume, short, nil)
	check("first open begins", f1, 52, resume, ok, first)
	check("explicit query preserves position", f1, 4096, explicit, ok, unknown)
	check("explicit query on a fresh open", f2, 4096, explicit, ok, unknown)
	check("different open begins", f2, 4096, resume, ok, first)
	check("first open continues", f1, 4096, resume, ok, second)
	check("first open ends", f1, 4096, resume, more, nil)
	check("empty buffer after exhaustion", f1, 0, resume, short, nil)
	check("short buffer after exhaustion", f1, 47, resume, short, nil)
	check("valid start SID after exhaustion", f1, 4096, quotaRequest(0, 1, nil, sid, 1), ok, second)
	check("start SID updates its own open", f1, 4096, resume, more, nil)
	check("restart first open", f1, 4096, restart, ok, first)
	check("second open position stays unchanged", f2, 4096, resume, ok, second)
	check("second open ends", f2, 4096, resume, more, nil)
}

func TestQuotaEnumerationOutputBounds(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	sid := []byte{1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0}
	record := quotaEntryBytes(sid, 12)
	linked := append(append([]byte(nil), record...), 1, 2, 3, 4)
	binary.LittleEndian.PutUint32(linked[:4], uint32(len(linked)))
	two := append(linked, record...)
	misaligned := append(append(bytes.Clone(record), 1, 2, 3), record...)
	binary.LittleEndian.PutUint32(misaligned[:4], 55)
	overlap := append(bytes.Clone(record[:48]), record...)
	binary.LittleEndian.PutUint32(overlap[:4], 48)
	padded := append(bytes.Clone(record), 1, 2, 3, 4)
	for _, tc := range []struct {
		name            string
		length          uint32
		maxTransact     uint32
		output          []byte
		written         int
		single          byte
		backing, status nt_status.NT_STATUS
		wantCall        bool
	}{
		{"two full entries", 256, 0, two, len(two), 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_SUCCESS, true},
		{"terminal padding removed", 256, 0, padded, len(padded), 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_SUCCESS, true},
		{"too many entries for ReturnSingle", 256, 0, two, len(two), 1, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"incomplete successful SID", 256, 0, record, len(record) - 1, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"misaligned output link", 256, 0, misaligned, len(misaligned), 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"overlapping output link", 256, 0, overlap, len(overlap), 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"over-reported bytes", 256, 0, record, 257, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"negative byte count", 256, 0, nil, -1, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"no data on successful status", 256, 0, nil, 0, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INTERNAL_ERROR, true},
		{"native error preserved", 256, 0, nil, 0, 0, nt_status.NT_STATUS_ACCESS_DENIED, nt_status.NT_STATUS_ACCESS_DENIED, true},
		{"provider reports unsupported volume at zero length", 0, 0, nil, 0, 0, nt_status.NT_STATUS_NOT_SUPPORTED, nt_status.NT_STATUS_NOT_SUPPORTED, true},
		{"beyond negotiated budget", 4097, 4096, nil, 0, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INVALID_PARAMETER, false},
		{"beyond credit charge", 65537, 0, nil, 0, 0, nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INVALID_PARAMETER, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			backend := quotaTestFS{FileSystem: memory, query: func(_ smb1.File, _, _ []byte, _, _ bool, output []byte) (int, nt_status.NT_STATUS) {
				called <- struct{}{}
				if len(output) != int(tc.length) {
					t.Errorf("provider got capacity %d, want %d", len(output), tc.length)
				}
				copy(output, tc.output)
				return tc.written, tc.backing
			}}
			config := server.Config{RequireSigning: true, MaxReadSize: tc.maxTransact, MaxWriteSize: tc.maxTransact}
			port := serveTestShare(t, config, &server.Share{Name: "files", FS: backend})
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			reply := quotaTestReply(t, c, file, tc.length, quotaRequest(tc.single, 0, nil, nil, 0))
			if got := nt_status.NT_STATUS(reply.Header.Status); got != tc.status {
				t.Errorf("quota query got %s, want %s", got, tc.status)
			}
			if got := len(called) != 0; got != tc.wantCall {
				t.Errorf("provider called = %t, want %t", got, tc.wantCall)
			}
			if reply.Header.Status == uint32(nt_status.NT_STATUS_SUCCESS) {
				want := bytes.Clone(tc.output)
				if len(want) > len(padded) {
					clear(want[52:56])
				} else {
					want = want[:52]
				}
				if response, ok := reply.Command.(*commands.QueryInfoResponse); !ok || !bytes.Equal(response.OutputBuffer, want) {
					t.Errorf("quota buffer = %v, want %x", reply.Command, want)
				}
			}
		})
	}
}
