package server_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/informationlevels"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	smb1types "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

const fileCompressionInformationClass = 28

type compressionInformationFS struct {
	smb1.FileSystem
	err error
}

func (f compressionInformationFS) FileCompressionInformation(path string, file smb1.File) (informationlevels.SMB_QUERY_FILE_COMRESSION_INFO, error) {
	if path != "plain.txt" || file == nil {
		return informationlevels.SMB_QUERY_FILE_COMRESSION_INFO{}, smb1.ErrNotFound
	}
	return informationlevels.SMB_QUERY_FILE_COMRESSION_INFO{
		Compressedfilesize:   smb1types.LARGE_INTEGER{QuadPart: 4096},
		Compressionformat:    2,
		Compressionunitshift: 16,
		Chunkshift:           12,
		Clustershift:         12,
		Reserved:             [3]smb1types.UCHAR{1, 2, 3},
	}, f.err
}

func TestFileCompressionInformation(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("plain.txt", bytes.Repeat([]byte{0x61}, 5000)); err != nil {
		t.Fatal(err)
	}
	if err := memory.Mkdir("directory"); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name       string
		backend    smb1.FileSystem
		path       string
		wantSize   uint64
		wantFormat [5]byte
		wantStatus nt_status.NT_STATUS
	}{
		{name: "uncompressed file", backend: memory, path: "plain.txt", wantSize: 5000},
		{name: "directory", backend: memory, path: "directory"},
		{name: "unsupported backend", backend: struct{ smb1.FileSystem }{memory}, path: "plain.txt", wantStatus: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "unsupported native compression metadata", backend: compressionInformationFS{FileSystem: memory, err: errors.ErrUnsupported},
			path: "plain.txt", wantStatus: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "native compression metadata", backend: compressionInformationFS{FileSystem: memory},
			path: "plain.txt", wantSize: 4096, wantFormat: [5]byte{2, 0, 16, 12, 12}},
		{name: "native access denied", backend: compressionInformationFS{FileSystem: memory, err: smb1.ErrAccessDenied},
			path: "plain.txt", wantStatus: nt_status.NT_STATUS_ACCESS_DENIED},
	} {
		t.Run(test.name, func(t *testing.T) {
			port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: test.backend})
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile(test.path, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)

			query := func(size uint32) *message.Message {
				t.Helper()
				req := commands.NewQueryInfoRequest()
				req.InfoType = commands.SMB2_0_INFO_FILE
				req.FileInfoClass = fileCompressionInformationClass
				req.FileId = file
				req.OutputBufferLength = size
				replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
				if err != nil {
					t.Fatal(err)
				}
				return replies[0]
			}
			if status := query(15).Header.Status; status != uint32(nt_status.NT_STATUS_INFO_LENGTH_MISMATCH) {
				t.Errorf("short compression record status %#08x, want STATUS_INFO_LENGTH_MISMATCH", status)
			}
			reply := query(16)
			if status := reply.Header.Status; status != uint32(test.wantStatus) {
				t.Errorf("FileCompressionInformation status %#08x, want %s", status, test.wantStatus)
				return
			}
			if test.wantStatus != 0 {
				return
			}
			response, ok := reply.Command.(*commands.QueryInfoResponse)
			if !ok {
				t.Fatalf("compression query response has type %T", reply.Command)
			}
			want := make([]byte, 16)
			binary.LittleEndian.PutUint64(want, test.wantSize)
			copy(want[8:], test.wantFormat[:])
			if !bytes.Equal(response.OutputBuffer, want) {
				t.Errorf("FileCompressionInformation = %x, want %x", response.OutputBuffer, want)
			}
		})
	}
}
