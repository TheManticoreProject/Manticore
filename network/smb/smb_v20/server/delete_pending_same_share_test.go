package server_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDeletePendingUntilLastSameShareClose(t *testing.T) {
	for _, tc := range []struct {
		name            string
		metadataOnly    bool
		firstDisconnect bool
		lastDisconnect  bool
		renameFirst     bool
	}{
		{name: "both explicit closes"},
		{name: "deleting tree disconnects", firstDisconnect: true},
		{name: "last metadata-only handle disconnects without IDs", metadataOnly: true, lastDisconnect: true},
		{name: "rename before the deleting handle closes", renameFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "target.txt"
			memory := replacementTestStore(t)
			var fs smb1.FileSystem = memory
			access := fileflags.FILE_READ_DATA | fileflags.FILE_READ_ATTRIBUTES | fileflags.DELETE
			if tc.metadataOnly {
				fs = lockPathFS{FileSystem: memory}
				access = fileflags.FILE_READ_ATTRIBUTES
			}
			a, b := deleteOnCloseTestConnections(t, fs)
			first := replacementTestOpen(t, a, path, fileflags.FILE_DELETE_ON_CLOSE)
			sibling, err := b.CreateFile(path, access, lockTestShare, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatalf("open sibling without delete-on-close: %v", err)
			}
			if tc.renameFirst {
				if err := b.RenameByHandle(sibling, "moved.txt", false); err != nil {
					t.Fatal(err)
				}
				path = "moved.txt"
			}
			if tc.firstDisconnect {
				if err := a.TreeDisconnect(); err != nil {
					t.Fatal(err)
				}
				if err := a.TreeConnect("files"); err != nil {
					t.Fatal(err)
				}
			} else if err := a.CloseFile(first); err != nil {
				t.Fatal(err)
			}

			if _, err := memory.Stat(path); err != nil {
				t.Errorf("first close removed the entry while the sibling was open: %v", err)
			}
			info, err := b.QueryFileStandardInfo(sibling)
			if err != nil || !info.DeletePending {
				t.Errorf("sibling FileStandardInformation = %+v, %v, want DeletePending", info, err)
			}
			all, err := b.QueryFileAllInfo(sibling)
			if err != nil || !all.Standard.DeletePending {
				t.Errorf("sibling FileAllInformation = %+v, %v, want DeletePending", all, err)
			}
			for _, disposition := range []uint32{fileflags.FILE_OPEN, fileflags.FILE_CREATE} {
				temp, err := a.CreateFile(path, fileflags.FILE_READ_ATTRIBUTES, lockTestShare, disposition, 0)
				if err == nil {
					_ = a.CloseFile(temp)
				}
				if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("CREATE disposition %d while sibling is open: %v, want STATUS_DELETE_PENDING", disposition, err)
				}
			}
			if !tc.metadataOnly {
				err := b.RenameByHandle(sibling, "other.txt", false)
				if err == nil || !strings.Contains(err.Error(), "0xc0000022") {
					t.Errorf("rename pending source: %v, want STATUS_ACCESS_DENIED", err)
				}
			}
			source := replacementTestOpen(t, a, "source.txt", 0)
			err = a.RenameByHandle(source, path, true)
			if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
				t.Errorf("replace pending target: %v, want STATUS_DELETE_PENDING", err)
			}
			if err = a.CloseFile(source); err != nil {
				t.Fatal(err)
			}

			if tc.lastDisconnect {
				err = b.TreeDisconnect()
			} else {
				err = b.CloseFile(sibling)
			}
			if err != nil {
				t.Fatal(err)
			}
			fresh, err := a.CreateFile(path, fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA, lockTestShare, fileflags.FILE_CREATE, 0)
			if err != nil {
				t.Fatalf("recreate after the last close: %v", err)
			}
			if n, err := a.WriteFile(fresh, 0, []byte("new")); n != 3 || err != nil {
				t.Fatalf("write replacement: %d bytes, %v", n, err)
			}
			if data, err := a.ReadFile(fresh, 0, 3); string(data) != "new" || err != nil {
				t.Fatalf("replacement read: %q, %v", data, err)
			}
		})
	}
}

func TestDeletePendingDirectoryKeepsItsEntriesConsistent(t *testing.T) {
	const dir = "pending"
	const childPath = `pending\child`
	for _, action := range []string{"create child", "rename child", "existing child", "unlisted child"} {
		t.Run(action, func(t *testing.T) {
			nonempty := action == "existing child" || action == "unlisted child"
			if action == "unlisted child" && runtime.GOOS != "linux" {
				t.Skip("requires a native Linux name that SMB cannot enumerate")
			}
			root := t.TempDir()
			localDir := filepath.Join(root, dir)
			if err := os.Mkdir(localDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "outside"), []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			if action == "unlisted child" {
				if err := os.WriteFile(filepath.Join(localDir, "bad:name"), []byte("existing"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			fs, err := newLocalFS(t, root, "FILES")
			if err != nil {
				t.Fatal(err)
			}
			a, b := deleteOnCloseTestConnections(t, fs)
			owner := replacementTestOpen(t, a, dir, fileflags.FILE_DIRECTORY_FILE|fileflags.FILE_DELETE_ON_CLOSE)
			sibling, err := b.CreateFile(dir, fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
			if err != nil {
				t.Fatal(err)
			}
			if action == "existing child" {
				child, err := a.CreateFile(childPath, fileflags.GENERIC_WRITE, lockTestShare, fileflags.FILE_CREATE, 0)
				if err != nil {
					t.Fatal(err)
				}
				if err := a.CloseFile(child); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.CloseFile(owner); err != nil {
				t.Errorf("first CLOSE: %v", err)
			}
			info, err := b.QueryFileStandardInfo(sibling)
			if want := !nonempty; err != nil || info.DeletePending != want {
				t.Errorf("sibling FileStandardInformation = %+v, %v, want DeletePending=%t", info, err, want)
			}

			switch action {
			case "create child":
				id, err := a.CreateFile(childPath, fileflags.GENERIC_WRITE, lockTestShare, fileflags.FILE_CREATE, 0)
				if err == nil {
					_ = a.CloseFile(id)
				}
				if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("CREATE under pending parent: %v, want STATUS_DELETE_PENDING", err)
				}
			case "rename child":
				source := replacementTestOpen(t, a, "outside", 0)
				err := a.RenameByHandle(source, childPath, false)
				if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("RENAME into pending parent: %v, want STATUS_DELETE_PENDING", err)
				}
				if err := a.CloseFile(source); err != nil {
					t.Fatal(err)
				}
			case "existing child":
				id, err := a.CreateFile(childPath, fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_OPEN, 0)
				if err != nil {
					t.Errorf("OPEN in nonempty directory: %v", err)
				} else if err := a.CloseFile(id); err != nil {
					t.Fatal(err)
				}
			}

			if err := b.CloseFile(sibling); err != nil {
				t.Errorf("final CLOSE: %v", err)
			}
			if nonempty {
				name := "child"
				if action == "unlisted child" {
					name = "bad:name"
				}
				if _, err := os.Stat(filepath.Join(localDir, name)); err != nil {
					t.Errorf("nonempty directory lost its child: %v", err)
				}
			} else if _, err := os.Lstat(localDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("pending directory survived final CLOSE: %v", err)
			}
		})
	}
}

func TestDeleteOnCloseRemovesUnlistableEmptyDirectory(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("requires unprivileged Linux directory permissions")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pending")
	if err := os.Mkdir(path, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := deleteOnCloseTestConnections(t, fs)
	owner, err := a.CreateFile("pending", fileflags.DELETE, lockTestShare, fileflags.FILE_OPEN,
		fileflags.FILE_DIRECTORY_FILE|fileflags.FILE_DELETE_ON_CLOSE)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.CloseFile(owner); err != nil {
		t.Errorf("CLOSE did not delete an empty but unlistable directory: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty directory survived last CLOSE: %v", err)
	}
}
