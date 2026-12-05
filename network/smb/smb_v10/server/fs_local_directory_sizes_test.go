package server

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
)

func TestDirectoryListingsReportFileDataSizes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "SUB"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "REGULAR"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	fs, err := NewLocalFileSystem(root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	_, client := fileServer(t, fs, false)

	t.Run("transaction search", func(t *testing.T) {
		entries, err := client.ListDirectory("")
		if err != nil {
			t.Fatal(err)
		}
		sizes := map[string]uint64{}
		for _, entry := range entries {
			sizes[entry.LongName] = entry.Size
		}
		checkDirectoryListingSizes(t, sizes)
	})

	t.Run("legacy search", func(t *testing.T) {
		req := commands.NewSearchRequest()
		req.MaxCount = 20
		req.SearchAttributes.SetAttributes(0x10)
		if err := req.FileName.SetString(`\*`); err != nil {
			t.Fatal(err)
		}
		status, body := sendLegacy(t, client, codes.SMB_COM_SEARCH, req)
		if status != 0 {
			t.Fatalf("SMB_COM_SEARCH status %#x", status)
		}
		sizes := map[string]uint64{}
		for _, entry := range searchEntriesOf(t, body) {
			sizes[entry.FileName.GetString()] = uint64(entry.FileSize)
		}
		checkDirectoryListingSizes(t, sizes)
	})

	// A directory stream can have nonzero sizes in a handle or path query.
	// The listing projection must drop those sizes in every level that carries them.
	attr := FileAttr{Name: "SUB", IsDir: true, Size: 4096, AllocationSize: 8192}
	for _, level := range []uint16{smbFindFileDirectoryInfo, smbFindFileFullDirectoryInfo, smbFindFileBothDirectoryInfo} {
		entry := encodeFindEntry(level, attr, true)
		if eof, alloc := binary.LittleEndian.Uint64(entry[40:48]), binary.LittleEndian.Uint64(entry[48:56]); eof != 0 || alloc != 0 {
			t.Errorf("level %#x directory sizes = %d, %d, want zero", level, eof, alloc)
		}
	}
	for _, level := range []uint16{smbInfoStandard, smbInfoQueryEaSize, smbInfoQueryEasFromLst} {
		entry := encodeFindEntry(level, attr, true)
		if eof, alloc := binary.LittleEndian.Uint32(entry[12:16]), binary.LittleEndian.Uint32(entry[16:20]); eof != 0 || alloc != 0 {
			t.Errorf("level %#x directory sizes = %d, %d, want zero", level, eof, alloc)
		}
	}
}

func checkDirectoryListingSizes(t *testing.T, sizes map[string]uint64) {
	t.Helper()
	for name, want := range map[string]uint64{"SUB": 0, "REGULAR": 5} {
		got, ok := sizes[name]
		if !ok || got != want {
			t.Errorf("size for %q = %d, present=%v, want %d", name, got, ok, want)
		}
	}
}
