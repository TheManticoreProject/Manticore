package server_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDeleteOnClosePreservesReplacementSymlink(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hardLink   bool
		setOnClose bool
	}{
		{name: "delete-on-close symlink"},
		{name: "disposition after replacement", setOnClose: true},
		{name: "delete-on-close hard link to the same referent", hardLink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, parent := deleteOnCloseSymlinkFixture(t)
			targetPath := filepath.Join(parent, "target.txt")
			if tc.hardLink {
				if err := os.Link(filepath.Join(parent, "data.txt"), targetPath); err != nil {
					t.Skipf("hard links unavailable: %v", err)
				}
			} else if err := os.Symlink("data.txt", targetPath); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
			entryRoot, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { entryRoot.Close() })
			sourceEntry, err := entryRoot.Lstat(filepath.Join("parent", "source.txt"))
			if err != nil {
				t.Fatal(err)
			}
			fs, err := newLocalFS(t, root, "FILES")
			if err != nil {
				t.Fatal(err)
			}
			a, b := deleteOnCloseTestConnections(t, fs)
			var options uint32 = fileflags.FILE_DELETE_ON_CLOSE
			if tc.setOnClose {
				options = 0
			}
			target := replacementTestOpen(t, a, `parent\target.txt`, options)
			source := replacementTestOpen(t, b, `parent\source.txt`, 0)
			if err := b.RenameByHandle(source, `alias\target.txt`, true); err != nil {
				t.Fatalf("replace via directory alias: %v", err)
			}
			if tc.setOnClose {
				if err := a.SetDeleteOnClose(target, true); err != nil {
					t.Fatalf("mark old handle delete-on-close: %v", err)
				}
			}
			if err := a.CloseFile(target); err != nil {
				t.Fatalf("close old target: %v", err)
			}
			replacement, err := entryRoot.Lstat(filepath.Join("parent", "target.txt"))
			if err != nil || !os.SameFile(sourceEntry, replacement) {
				t.Fatalf("closing old target lost its replacement symlink: %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(parent, "data.txt")); err != nil || string(data) != "original" {
				t.Fatalf("referent data = %q, error %v", data, err)
			}
		})
	}
}

func TestDeleteOnCloseRemovesOriginalSymlinkAfterRename(t *testing.T) {
	root, parent := deleteOnCloseSymlinkFixture(t)
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := deleteOnCloseTestConnections(t, fs)
	opened := replacementTestOpen(t, a, `alias\source.txt`, fileflags.FILE_DELETE_ON_CLOSE)
	if err := a.RenameByHandle(opened, `parent\moved.txt`, false); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseFile(opened); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "moved.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("close did not remove the original link under its new name: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(parent, "data.txt")); err != nil || string(data) != "original" {
		t.Fatalf("referent data = %q, error %v", data, err)
	}
}

func deleteOnCloseSymlinkFixture(t *testing.T) (root, parent string) {
	t.Helper()
	root = t.TempDir()
	parent = filepath.Join(root, "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "data.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data.txt", filepath.Join(parent, "source.txt")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if err := os.Symlink("parent", filepath.Join(root, "alias")); err != nil {
		t.Skipf("directory symbolic links unavailable: %v", err)
	}
	return root, parent
}
