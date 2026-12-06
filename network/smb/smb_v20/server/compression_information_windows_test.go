package server_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"golang.org/x/sys/windows"
)

func TestWindowsLocalFileCompressionInformation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "data.txt")
	const fileSize = 5000
	if err := os.WriteFile(path, bytes.Repeat([]byte{0x61}, fileSize), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	c := startMaximalAccessShare(t, fs, false)
	query := func(name string) []byte {
		t.Helper()
		file, err := c.CreateFile(name, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseFile(file)
		raw, err := c.QueryInfo(file, commands.SMB2_0_INFO_FILE, fileCompressionInformationClass, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) != 16 {
			t.Fatalf("compression record for %s has length %d, want 16", name, len(raw))
		}
		return raw
	}

	if directory := query("directory"); !bytes.Equal(directory, make([]byte, 16)) {
		t.Errorf("uncompressed directory record = %x, want all zero bytes", directory)
	}
	if plain := query("data.txt"); binary.LittleEndian.Uint64(plain) != fileSize || !bytes.Equal(plain[8:], make([]byte, 8)) {
		t.Errorf("uncompressed file record = %x, want size %d and format NONE", plain, fileSize)
	}

	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	const fsctlSetCompression = 0x0009c040
	format := uint16(2)
	var written uint32
	err = windows.DeviceIoControl(windows.Handle(file.Fd()), fsctlSetCompression,
		(*byte)(unsafe.Pointer(&format)), 2, nil, 0, &written, nil)
	if closeErr := file.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		t.Logf("Windows test volume does not support setting compression: %v", err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}

	compressed := query("data.txt")
	size := binary.LittleEndian.Uint64(compressed)
	if size == 0 || size >= fileSize || binary.LittleEndian.Uint16(compressed[8:]) != 2 ||
		compressed[10] == 0 || compressed[11] == 0 || compressed[12] == 0 {
		t.Errorf("compressed file record = %x, want reduced size, LZNT1 and nonzero shifts", compressed)
	}
}
