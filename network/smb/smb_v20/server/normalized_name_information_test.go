package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

const fileNormalizedNameInformationClass = 48

func queryNormalizedName(t *testing.T, c *client.Client, file types.SMB2_FILEID, size uint32) *message.Message {
	t.Helper()
	req := commands.NewQueryInfoRequest()
	req.InfoType = commands.SMB2_0_INFO_FILE
	req.FileInfoClass = fileNormalizedNameInformationClass
	req.FileId = file
	req.OutputBufferLength = size
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	return replies[0]
}

func checkNormalizedName(t *testing.T, reply *message.Message, fullName, prefix string, status nt_status.NT_STATUS) {
	t.Helper()
	if got := reply.Header.Status; got != uint32(status) {
		t.Errorf("normalized name status %#08x, want %s", got, status)
		return
	}
	if status != nt_status.NT_STATUS_SUCCESS && status != nt_status.NT_STATUS_BUFFER_OVERFLOW {
		return
	}
	response, ok := reply.Command.(*commands.QueryInfoResponse)
	if !ok {
		t.Fatalf("normalized name response has type %T", reply.Command)
	}
	want := binary.LittleEndian.AppendUint32(nil, uint32(len(utf16.EncodeUTF16LE(fullName))))
	want = append(want, utf16.EncodeUTF16LE(prefix)...)
	if !bytes.Equal(response.OutputBuffer, want) {
		t.Errorf("normalized name record = %x, want %x", response.OutputBuffer, want)
	}
}

func TestNormalizedNameInformation(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	const original = `A🌐Folder/Exact.TXT`
	const alias = "A🌐Folder/Alias.TXT"
	if err := memory.AddFile(original, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := memory.Link(original, alias); err != nil {
		t.Fatal(err)
	}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: memory})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	const shareAll = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	root, err := c.CreateFile("", fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(root)
	checkNormalizedName(t, queryNormalizedName(t, c, root, 8), "", "", nt_status.NT_STATUS_SUCCESS)

	file, err := c.CreateFile(`A🌐Folder\Alias.TXT`, fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(file)
	const opened = `A🌐Folder\Alias.TXT`
	fullSize := uint32(4 + len(utf16.EncodeUTF16LE(opened)))
	checkNormalizedName(t, queryNormalizedName(t, c, file, fullSize), opened, opened, nt_status.NT_STATUS_SUCCESS)
	checkNormalizedName(t, queryNormalizedName(t, c, file, 7), "", "", nt_status.NT_STATUS_INFO_LENGTH_MISMATCH)
	checkNormalizedName(t, queryNormalizedName(t, c, file, 8), opened, "A", nt_status.NT_STATUS_BUFFER_OVERFLOW)
	checkNormalizedName(t, queryNormalizedName(t, c, file, 9), opened, "A", nt_status.NT_STATUS_BUFFER_OVERFLOW)
	checkNormalizedName(t, queryNormalizedName(t, c, file, 10), opened, "A🌐", nt_status.NT_STATUS_BUFFER_OVERFLOW)
	checkNormalizedName(t, queryNormalizedName(t, c, file, fullSize-1), opened, `A🌐Folder\Alias.TX`, nt_status.NT_STATUS_BUFFER_OVERFLOW)

	other, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := other.CreateFile("A🌐Folder", fileflags.DELETE|fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer other.CloseFile(dir)
	if err := other.RenameByHandle(dir, "Renamed", false); err != nil {
		t.Fatal(err)
	}
	const renamed = `Renamed\Alias.TXT`
	checkNormalizedName(t, queryNormalizedName(t, c, file, 4096), renamed, renamed, nt_status.NT_STATUS_SUCCESS)
}

type normalizedNameFS struct {
	smb1.FileSystem
	name string
}

func (f normalizedNameFS) NormalizedName(string, smb1.File) (string, error) {
	return f.name, nil
}

func TestNormalizedNameInformationCapabilities(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		fs      smb1.FileSystem
		dialect dialects.Dialect
		status  nt_status.NT_STATUS
	}{
		{"older dialect", memory, dialects.SMB2_DIALECT_3_0_2, nt_status.NT_STATUS_NOT_SUPPORTED},
		{"unknown backend", struct{ smb1.FileSystem }{memory}, dialects.SMB2_DIALECT_3_1_1, nt_status.NT_STATUS_NOT_SUPPORTED},
		{"parent traversal", normalizedNameFS{memory, "../sibling.txt"}, dialects.SMB2_DIALECT_3_1_1, nt_status.NT_STATUS_NOT_SUPPORTED},
		{"absolute path", normalizedNameFS{memory, `C:\Outside\file.txt`}, dialects.SMB2_DIALECT_3_1_1, nt_status.NT_STATUS_NOT_SUPPORTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: test.fs})
			c, err := dial(t, port, test.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			checkNormalizedName(t, queryNormalizedName(t, c, file, 4096), "", "", test.status)
		})
	}
}

func TestLocalNormalizedNameInformation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("no native normalized-name provider on this platform")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "Exact"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Exact", "Mixed.TXT"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	c := startMaximalAccessShare(t, fs, false)
	input := `Exact\Mixed.TXT`
	dirInput := "Exact"
	if runtime.GOOS == "windows" {
		input = `eXaCt\mixed.txt`
		dirInput = "eXaCt"
	}
	dir, err := c.CreateFile(dirInput, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(dir)
	checkNormalizedName(t, queryNormalizedName(t, c, dir, 4096), "Exact", "Exact", nt_status.NT_STATUS_SUCCESS)
	created, err := c.CreateFile("Created", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_CREATE, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(created)
	checkNormalizedName(t, queryNormalizedName(t, c, created, 4096), "Created", "Created", nt_status.NT_STATUS_SUCCESS)
	file, err := c.CreateFile(input, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(file)
	const name = `Exact\Mixed.TXT`
	checkNormalizedName(t, queryNormalizedName(t, c, file, 4096), name, name, nt_status.NT_STATUS_SUCCESS)
	if runtime.GOOS == "linux" {
		outside := filepath.Join(t.TempDir(), "Outside.txt")
		if err := os.Rename(filepath.Join(root, "Exact", "Mixed.TXT"), outside); err != nil {
			t.Fatal(err)
		}
		checkNormalizedName(t, queryNormalizedName(t, c, file, 4096), "", "", nt_status.NT_STATUS_NOT_SUPPORTED)
	}
}

func TestLocalNormalizedNameDirectoryReplacement(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a directory symlink in the share")
	}
	root := t.TempDir()
	for _, name := range []string{"Opened", "Different"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	c := startMaximalAccessShare(t, fs, false)
	dir, err := c.CreateFile("Opened", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(dir)
	checkNormalizedName(t, queryNormalizedName(t, c, dir, 4096), "Opened", "Opened", nt_status.NT_STATUS_SUCCESS)
	path := filepath.Join(root, "Opened")
	renamed := filepath.Join(root, "Renamed")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Different", path); err != nil {
		t.Fatal(err)
	}
	checkNormalizedName(t, queryNormalizedName(t, c, dir, 4096), "Renamed", "Renamed", nt_status.NT_STATUS_SUCCESS)
	if err := os.Rename(renamed, filepath.Join(t.TempDir(), "Outside")); err != nil {
		t.Fatal(err)
	}
	checkNormalizedName(t, queryNormalizedName(t, c, dir, 4096), "", "", nt_status.NT_STATUS_NOT_SUPPORTED)
}
