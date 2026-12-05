package server_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestStorageFileIdentitySurvivesRename(t *testing.T) {
	t.Run("memory share", func(t *testing.T) {
		fs, port := startServer(t, server.Config{RequireSigning: true})
		if err := fs.Link("hello.txt", "alias.txt"); err != nil {
			t.Fatal(err)
		}
		c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
		if err != nil {
			t.Fatal(err)
		}
		checkStorageFileIdentity(t, c)
	})
	t.Run("local share", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
		fs, err := newLocalFS(t, root, "FILES")
		if err != nil {
			t.Fatal(err)
		}
		if err := fs.Link("hello.txt", "alias.txt"); err != nil {
			t.Fatal(err)
		}
		checkStorageFileIdentity(t, startMaximalAccessShare(t, fs, false))
	})
}

func checkStorageFileIdentity(t *testing.T, c *client.Client) {
	t.Helper()
	const shareAll = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	file, err := c.CreateFile("hello.txt", fileflags.DELETE|fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(file)
	before := storageFileIndex(t, c, file)
	if before == 0 || before == ^uint64(0) {
		t.Fatalf("file ID %#x does not identify a stored file", before)
	}
	if err := c.RenameByHandle(file, "renamed.txt", false); err != nil {
		t.Fatal(err)
	}
	if after := storageFileIndex(t, c, file); after != before {
		t.Errorf("renaming changed the open file's ID from %#x to %#x", before, after)
	}
	reopened, err := c.CreateFile("renamed.txt", fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(reopened)
	if after := storageFileIndex(t, c, reopened); after != before {
		t.Errorf("reopening the renamed file produced ID %#x, want %#x", after, before)
	}
	all, err := c.QueryFileAllInfo(reopened)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(all.IndexNumber) != before {
		t.Errorf("FileAllInformation returned ID %#x, want %#x", uint64(all.IndexNumber), before)
	}
	alias, err := c.CreateFile("alias.txt", fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(alias)
	if got := storageFileIndex(t, c, alias); got != before {
		t.Errorf("hard link returned ID %#x, want %#x", got, before)
	}
	dir, err := c.CreateFile("", fileflags.FILE_LIST_DIRECTORY, shareAll, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(dir)
	list, err := c.QueryDirectory(dir, uint8(infoclass.FileIdBothDirectoryInformation), "renamed.txt", commands.SMB2_RESTART_SCANS)
	if err != nil {
		t.Fatal(err)
	}
	entries := filesystem.ParseFileIdBothDirectoryInformationList(list)
	if len(entries) != 1 || uint64(entries[0].FileId) != before {
		t.Errorf("FileIdBothDirectoryInformation = %+v, want renamed.txt with ID %#x", entries, before)
	}
	list, err = c.QueryDirectory(dir, uint8(infoclass.FileIdFullDirectoryInformation), "alias.txt", commands.SMB2_RESTART_SCANS)
	if err != nil {
		t.Fatal(err)
	}
	var full filesystem.FileIdFullDirectoryInformation
	if err := full.Unmarshal(list); err != nil {
		t.Fatal(err)
	}
	if full.FileName != "alias.txt" || uint64(full.FileId) != before {
		t.Errorf("FileIdFullDirectoryInformation returned %q with ID %#x, want alias.txt with ID %#x",
			full.FileName, uint64(full.FileId), before)
	}
	replacement, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_CREATE, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(replacement)
	if index := storageFileIndex(t, c, replacement); index == before || index == 0 || index == ^uint64(0) {
		t.Errorf("distinct file at the original name has invalid ID %#x", index)
	}

	folder, err := c.CreateFile("folder", fileflags.DELETE|fileflags.FILE_READ_ATTRIBUTES, shareAll, fileflags.FILE_CREATE, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(folder)
	folderIndex := storageFileIndex(t, c, folder)
	if err := c.RenameByHandle(folder, "new-folder", false); err != nil {
		t.Fatal(err)
	}
	if after := storageFileIndex(t, c, folder); after != folderIndex || after == 0 || after == ^uint64(0) {
		t.Errorf("renamed directory returned ID %#x, want %#x", after, folderIndex)
	}
}

func storageFileIndex(t *testing.T, c *client.Client, file types.SMB2_FILEID) uint64 {
	t.Helper()
	wire, err := c.QueryInfo(file, commands.SMB2_0_INFO_FILE, uint8(infoclass.FileInternalInformation), 0)
	if err != nil || len(wire) != 8 {
		t.Fatalf("FileInternalInformation = %x, %v", wire, err)
	}
	return binary.LittleEndian.Uint64(wire)
}
