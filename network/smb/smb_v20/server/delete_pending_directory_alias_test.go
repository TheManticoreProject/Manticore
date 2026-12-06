package server_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDeletePendingFollowsRenameThroughDirectoryAlias(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("requires native directory-name normalization")
	}
	for _, tc := range []struct {
		name      string
		lastOwner bool
	}{
		{name: "deleting open closes last", lastOwner: true},
		{name: "ordinary alias open closes last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, parent := deleteOnCloseSymlinkFixture(t)
			unrelated := filepath.Join(parent, "other.txt")
			if err := os.Symlink("data.txt", unrelated); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
			fs, err := newLocalFS(t, root, "FILES")
			if err != nil {
				t.Fatal(err)
			}
			a, b := deleteOnCloseTestConnections(t, fs)
			owner := replacementTestOpen(t, a, `parent\source.txt`, fileflags.FILE_DELETE_ON_CLOSE)
			alias := replacementTestOpen(t, b, `alias\source.txt`, 0)
			other := replacementTestOpen(t, b, `alias\other.txt`, 0)
			if err := b.RenameByHandle(alias, `parent\moved.txt`, false); err != nil {
				t.Fatal(err)
			}
			if tc.lastOwner {
				if err := b.CloseFile(alias); err != nil {
					t.Fatal(err)
				}
				if err := a.CloseFile(owner); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := a.CloseFile(owner); err != nil {
					t.Fatal(err)
				}
				info, err := b.QueryFileStandardInfo(alias)
				if err != nil || !info.DeletePending {
					t.Errorf("alias open FileStandardInformation = %+v, %v, want DeletePending", info, err)
				}
				fresh, err := a.CreateFile(`alias\moved.txt`, fileflags.FILE_READ_ATTRIBUTES, lockTestShare, fileflags.FILE_OPEN, 0)
				if err == nil {
					_ = a.CloseFile(fresh)
				}
				if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("open moved name through directory alias: %v, want STATUS_DELETE_PENDING", err)
				}
				if err := b.CloseFile(alias); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Lstat(filepath.Join(parent, "moved.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("renamed original survived last CLOSE: %v", err)
			}
			if _, err := os.Lstat(unrelated); err != nil {
				t.Errorf("unrelated link to the same referent was removed: %v", err)
			}
			if data, err := b.ReadFile(other, 0, 8); string(data) != "original" || err != nil {
				t.Fatalf("unrelated handle lost its referent: %q, %v", data, err)
			}
		})
	}
}

func TestDeleteOnCloseTracksSpellingWhenDirectoryAliasItselfMoves(t *testing.T) {
	root, parent := deleteOnCloseSymlinkFixture(t)
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	a, b := deleteOnCloseTestConnections(t, fs)
	file := replacementTestOpen(t, a, `alias\source.txt`, fileflags.FILE_DELETE_ON_CLOSE)
	directory := replacementTestOpen(t, b, "alias", fileflags.FILE_DIRECTORY_FILE)
	if err := b.RenameByHandle(directory, "movedAlias", false); err != nil {
		t.Fatal(err)
	}
	info, err := a.QueryFileAllInfo(file)
	if err != nil || info.FileName != `\movedAlias\source.txt` {
		t.Errorf("file info after moving the literal directory alias = %+v, %v", info, err)
	}
	if err := a.CloseFile(file); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "source.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the original child survived CLOSE after its path alias moved: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "movedAlias")); err != nil {
		t.Fatalf("the renamed directory alias was lost: %v", err)
	}
}

func TestDeleteOnCloseTracksEntryWhenNestedDirectoryAliasMoves(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("requires native directory-name normalization")
	}
	root, parent := deleteOnCloseSymlinkFixture(t)
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(real, "child.txt")
	if err := os.WriteFile(child, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "real"), filepath.Join(parent, "through")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	a, b := deleteOnCloseTestConnections(t, fs)
	file := replacementTestOpen(t, a, `parent\through\child.txt`, fileflags.FILE_DELETE_ON_CLOSE)
	directory := replacementTestOpen(t, b, `alias\through`, fileflags.FILE_DIRECTORY_FILE)
	if err := b.RenameByHandle(directory, `parent\renamed`, false); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseFile(file); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(child); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the original child survived CLOSE after its path alias moved: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "renamed")); err != nil {
		t.Fatalf("the renamed directory alias was lost: %v", err)
	}
}
