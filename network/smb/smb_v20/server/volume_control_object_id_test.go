package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

type volumeMetadataFS struct {
	smb1.FileSystem
	control, objectID []byte
	objectStatus      nt_status.NT_STATUS
}

func (f volumeMetadataFS) QueryVolumeMetadata(file smb1.File, class infoclass.FsInformationClass) ([]byte, nt_status.NT_STATUS) {
	if file == nil {
		return nil, nt_status.NT_STATUS_FILE_CLOSED
	}
	switch class {
	case infoclass.FileFsControlInformation:
		return f.control, nt_status.NT_STATUS_SUCCESS
	case infoclass.FileFsObjectIdInformation:
		return f.objectID, f.objectStatus
	default:
		return nil, nt_status.NT_STATUS_INVALID_INFO_CLASS
	}
}

func volumeMetadataReply(t *testing.T, c *client.Client, file types.SMB2_FILEID, class infoclass.FsInformationClass, length uint32) *message.Message {
	t.Helper()
	req := commands.NewQueryInfoRequest()
	req.InfoType = commands.SMB2_0_INFO_FILESYSTEM
	req.FileInfoClass = uint8(class)
	req.FileId = file
	req.OutputBufferLength = length
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	return replies[0]
}

func checkVolumeMetadata(t *testing.T, reply *message.Message, status nt_status.NT_STATUS, want []byte) {
	t.Helper()
	if got := reply.Header.Status; got != uint32(status) {
		t.Errorf("volume query status %#08x, want %s", got, status)
		return
	}
	if status != nt_status.NT_STATUS_SUCCESS {
		return
	}
	response, ok := reply.Command.(*commands.QueryInfoResponse)
	if !ok {
		t.Fatalf("volume query response has type %T", reply.Command)
	}
	if !bytes.Equal(response.OutputBuffer, want) {
		t.Errorf("volume query = %x, want %x", response.OutputBuffer, want)
	}
}

func TestVolumeControlObjectID(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	control := make([]byte, filesystem.FileFsControlInformationSize)
	binary.LittleEndian.PutUint64(control[24:], 0x1234567887654321)
	binary.LittleEndian.PutUint64(control[32:], 0xabcdeffedcba1234)
	binary.LittleEndian.PutUint32(control[40:], 0x00000003)
	objectID := make([]byte, 64)
	for i := range objectID {
		objectID[i] = byte(i + 1)
	}
	backendControl := bytes.Clone(control)
	copy(backendControl[44:], []byte{1, 2, 3, 4})
	metadata := volumeMetadataFS{FileSystem: memory, control: backendControl, objectID: objectID}
	for _, test := range []struct {
		name   string
		fs     smb1.FileSystem
		access uint32
		class  infoclass.FsInformationClass
		size   uint32
		status nt_status.NT_STATUS
		want   []byte
	}{
		{"control", metadata, fileflags.FILE_READ_DATA, infoclass.FileFsControlInformation, 48, nt_status.NT_STATUS_SUCCESS, control},
		{"control requires read data", metadata, fileflags.FILE_READ_ATTRIBUTES, infoclass.FileFsControlInformation, 48, nt_status.NT_STATUS_ACCESS_DENIED, nil},
		{"object ID with metadata-only open", metadata, fileflags.FILE_READ_ATTRIBUTES, infoclass.FileFsObjectIdInformation, 64, nt_status.NT_STATUS_SUCCESS, objectID},
		{"object ID absent", volumeMetadataFS{FileSystem: memory, objectStatus: nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND},
			fileflags.FILE_READ_ATTRIBUTES, infoclass.FileFsObjectIdInformation, 64, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND, nil},
		{"truncated backend object ID", volumeMetadataFS{FileSystem: memory, objectID: objectID[:63]},
			fileflags.FILE_READ_ATTRIBUTES, infoclass.FileFsObjectIdInformation, 64, nt_status.NT_STATUS_INTERNAL_ERROR, nil},
		{"control unsupported", memory, fileflags.FILE_READ_DATA, infoclass.FileFsControlInformation, 48, nt_status.NT_STATUS_NOT_SUPPORTED, nil},
		{"object ID unsupported", memory, fileflags.FILE_READ_ATTRIBUTES, infoclass.FileFsObjectIdInformation, 64, nt_status.NT_STATUS_NOT_SUPPORTED, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: test.fs})
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", test.access, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			checkVolumeMetadata(t, volumeMetadataReply(t, c, file, test.class, test.size-1), nt_status.NT_STATUS_INFO_LENGTH_MISMATCH, nil)
			checkVolumeMetadata(t, volumeMetadataReply(t, c, file, test.class, test.size), test.status, test.want)
		})
	}
}

func TestWindowsVolumeControlObjectID(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses a Windows volume provider")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	local, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := any(local).(interface {
		QueryVolumeMetadata(smb1.File, infoclass.FsInformationClass) ([]byte, nt_status.NT_STATUS)
	})
	if !ok {
		t.Fatal("Windows local filesystem lacks its volume provider")
	}
	c := startMaximalAccessShare(t, local, false)
	for _, path := range []string{"", "hello.txt"} {
		t.Run(path, func(t *testing.T) {
			localFile, err := local.Open(path, smb1.OpenFlags{Read: true})
			if err != nil {
				t.Fatal(err)
			}
			defer localFile.Close()
			file, err := c.CreateFile(path, fileflags.FILE_READ_DATA, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			for class, size := range map[infoclass.FsInformationClass]uint32{
				infoclass.FileFsControlInformation:  48,
				infoclass.FileFsObjectIdInformation: 64,
			} {
				want, status := provider.QueryVolumeMetadata(localFile, class)
				switch status {
				case nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_NOT_SUPPORTED, nt_status.NT_STATUS_ACCESS_DENIED,
					nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND, nt_status.NT_STATUS_VOLUME_NOT_UPGRADED:
				default:
					t.Fatalf("native volume class %d returned unexpected %s", class, status)
				}
				checkVolumeMetadata(t, volumeMetadataReply(t, c, file, class, size), status, want)
			}
		})
	}
}
