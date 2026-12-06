package server_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

const fileIDInformationClass = 59

type fileIDInformationFS struct {
	smb1.FileSystem
	fileID [16]byte
	err    error
}

var backingFileID = [16]byte{0x17, 0x29, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xcd, 0xab, 0x98, 0x76, 0x54, 0x32, 0x21, 0x71}
var unavailableFileID = [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

const backingVolumeID = uint64(0xfedcba9876543210)

func (f fileIDInformationFS) FileIDInformation(path string, file smb1.File) (uint64, [16]byte, error) {
	if path != "hello.txt" || file == nil {
		return 0, [16]byte{}, fs.ErrInvalid
	}
	return backingVolumeID, f.fileID, f.err
}

func TestFileIdInformation(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	attr, err := memory.Stat("hello.txt")
	if err != nil || attr.VolumeID == 0 || attr.FileID == 0 {
		t.Fatalf("invalid fixture identity: %+v, %v", attr, err)
	}

	for _, test := range []struct {
		name      string
		backend   smb1.FileSystem
		serverMax []dialects.Dialect
		dialect   dialects.Dialect
		volumeID  uint64
		fileID    [16]byte
		status    nt_status.NT_STATUS
	}{
		{name: "backing 128-bit ID", backend: fileIDInformationFS{FileSystem: memory, fileID: backingFileID},
			dialect: dialects.SMB2_DIALECT_3_1_1, volumeID: backingVolumeID, fileID: backingFileID},
		{name: "SMB2 connection to SMB3 server", backend: fileIDInformationFS{FileSystem: memory, fileID: backingFileID},
			dialect: dialects.SMB2_DIALECT_2_1_0, volumeID: backingVolumeID, fileID: backingFileID},
		{name: "no native 128-bit file IDs", backend: memory,
			dialect: dialects.SMB2_DIALECT_3_1_1, volumeID: attr.VolumeID},
		{name: "native filesystem does not support 128-bit IDs", backend: fileIDInformationFS{FileSystem: memory, err: errors.ErrUnsupported},
			dialect: dialects.SMB2_DIALECT_3_1_1, volumeID: attr.VolumeID},
		{name: "native 128-bit file ID unavailable", backend: fileIDInformationFS{FileSystem: memory, fileID: unavailableFileID},
			dialect: dialects.SMB2_DIALECT_3_1_1, volumeID: backingVolumeID, fileID: unavailableFileID},
		{name: "native identity access denied", backend: fileIDInformationFS{FileSystem: memory, err: smb1.ErrAccessDenied},
			dialect: dialects.SMB2_DIALECT_3_1_1, status: nt_status.NT_STATUS_ACCESS_DENIED},
		{name: "SMB2-only server", backend: memory, serverMax: []dialects.Dialect{dialects.SMB2_DIALECT_2_1_0},
			dialect: dialects.SMB2_DIALECT_2_1_0, status: nt_status.NT_STATUS_NOT_SUPPORTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			port := serveTestShare(t, server.Config{RequireSigning: true, Dialects: test.serverMax}, &server.Share{Name: "files", FS: test.backend})
			c, err := dial(t, port, test.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)

			if test.status != 0 {
				if status := queryInfoStatus(t, c, file, fileIDInformationClass); status != uint32(test.status) {
					t.Errorf("FileIdInformation status %#08x, want %s", status, test.status)
				}
				return
			}

			raw, err := c.QueryInfo(file, commands.SMB2_0_INFO_FILE, fileIDInformationClass, 0)
			if err != nil {
				t.Fatal(err)
			}
			want := append(binary.LittleEndian.AppendUint64(nil, test.volumeID), test.fileID[:]...)
			if !bytes.Equal(raw, want) {
				t.Errorf("FileIdInformation = %x, want %x", raw, want)
			}
			req := commands.NewQueryInfoRequest()
			req.InfoType = commands.SMB2_0_INFO_FILE
			req.FileInfoClass = fileIDInformationClass
			req.FileId = file
			req.OutputBufferLength = 23
			replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
			if err != nil {
				t.Fatal(err)
			}
			if status := replies[0].Header.Status; status != uint32(nt_status.NT_STATUS_INFO_LENGTH_MISMATCH) {
				t.Errorf("short FileIdInformation status %#08x, want STATUS_INFO_LENGTH_MISMATCH", status)
			}
		})
	}
}

func TestLocalFileIdInformation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	local, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	c := startMaximalAccessShare(t, local, false)
	for _, path := range []string{"hello.txt", "directory"} {
		t.Run(path, func(t *testing.T) {
			// Compare against the same backing object queried without SMB.
			native, hasNative := any(local).(interface {
				FileIDInformation(string, smb1.File) (uint64, [16]byte, error)
			})
			if runtime.GOOS == "windows" && !hasNative {
				t.Fatal("Windows local filesystem lacks its FILE_ID_INFO provider")
			}
			attr, err := local.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			volumeID := attr.VolumeID
			var fileID [16]byte
			if hasNative {
				handle, err := local.Open(path, smb1.OpenFlags{Read: true})
				if err != nil {
					t.Fatal(err)
				}
				defer handle.Close()
				nativeVolume, nativeID, err := native.FileIDInformation(path, handle)
				switch {
				case err == nil:
					volumeID, fileID = nativeVolume, nativeID
				case !errors.Is(err, errors.ErrUnsupported):
					t.Fatalf("local FILE_ID_INFO query failed: %v", err)
				}
			}
			file, err := c.CreateFile(path, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			raw, err := c.QueryInfo(file, commands.SMB2_0_INFO_FILE, fileIDInformationClass, 0)
			if err != nil {
				t.Fatal(err)
			}
			want := append(binary.LittleEndian.AppendUint64(nil, volumeID), fileID[:]...)
			if !bytes.Equal(raw, want) {
				t.Errorf("FileIdInformation = %x, want backing identity %x", raw, want)
			}
		})
	}
}
