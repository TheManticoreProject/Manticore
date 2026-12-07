//go:build linux || windows

package server

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLocalFileSystemReportsDistinctTimestamps(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "timestamps.txt")
	createdAfter := time.Now().Add(-time.Second)
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	createdBefore := time.Now().Add(time.Second)

	accessed := time.Date(2030, 3, 10, 13, 30, 0, 0, time.UTC)
	modified := time.Date(2002, 1, 5, 6, 0, 0, 0, time.UTC)
	changedAfter := time.Now().Add(-time.Second)
	if err := os.Chtimes(path, accessed, modified); err != nil {
		t.Fatal(err)
	}
	changedBefore := time.Now().Add(time.Second)

	fs, err := NewLocalFileSystem(root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })

	checkTimes := func(t *testing.T, attr FileAttr, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if !attr.Accessed.Equal(accessed) || !attr.Modified.Equal(modified) {
			t.Errorf("access=%v modified=%v, want %v and %v", attr.Accessed, attr.Modified, accessed, modified)
		}
		if runtime.GOOS == "linux" && (attr.Changed.Before(changedAfter) || attr.Changed.After(changedBefore)) {
			t.Errorf("change=%v, want host metadata change between %v and %v", attr.Changed, changedAfter, changedBefore)
		}
		if runtime.GOOS == "windows" && (attr.Created.Before(createdAfter) || attr.Created.After(createdBefore)) {
			t.Errorf("creation=%v, want host creation between %v and %v", attr.Created, createdAfter, createdBefore)
		}
	}

	t.Run("path", func(t *testing.T) {
		attr, err := fs.Stat("timestamps.txt")
		checkTimes(t, attr, err)
	})
	t.Run("open handle", func(t *testing.T) {
		f, err := fs.Open("timestamps.txt", OpenFlags{Read: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		attr, err := f.Stat()
		checkTimes(t, attr, err)
	})
	t.Run("directory entry", func(t *testing.T) {
		entries, err := fs.ReadDir("", "timestamps.txt")
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("listing has %d matches, want 1", len(entries))
		}
		checkTimes(t, entries[0].Attr, nil)
	})
}
