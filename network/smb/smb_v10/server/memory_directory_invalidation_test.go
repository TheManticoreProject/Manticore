package server

import (
	"slices"
	"testing"
)

func TestMemoryDirectoryLeaseInvalidation(t *testing.T) {
	tests := []struct {
		name        string
		change      func(*MemoryFileSystem, File) error
		directories []string
	}{
		{"seeded child", func(fs *MemoryFileSystem, _ File) error { return fs.AddFile("left/new", nil) }, []string{"left"}},
		{"new directory", func(fs *MemoryFileSystem, _ File) error { return fs.Mkdir("left/new") }, []string{"left"}},
		{"hard link", func(fs *MemoryFileSystem, _ File) error { return fs.Link("left/file", "right/new") }, []string{"right"}},
		{"shared attributes", func(fs *MemoryFileSystem, _ File) error {
			return fs.SetAttr("left/file", FileAttr{Hidden: true}, AttrMask{Hidden: true})
		}, []string{"left", "right"}},
		{"shared truncate", func(_ *MemoryFileSystem, f File) error { return f.Truncate(1) }, []string{"left", "right"}},
		{"shared write", func(_ *MemoryFileSystem, f File) error {
			_, err := f.WriteAt([]byte("changed"), 0)
			return err
		}, []string{"left", "right"}},
		{"create", func(fs *MemoryFileSystem, _ File) error {
			f, err := fs.Open("left/new", OpenFlags{Create: true})
			if err != nil {
				return err
			}
			return f.Close()
		}, []string{"left"}},
		{"overwrite", func(fs *MemoryFileSystem, _ File) error {
			f, err := fs.Open("left/file", OpenFlags{Write: true, Truncate: true})
			if err != nil {
				return err
			}
			return f.Close()
		}, []string{"left", "right"}},
		{"remove child", func(fs *MemoryFileSystem, _ File) error { return fs.Remove("left/file") }, []string{"left"}},
		{"remove directory", func(fs *MemoryFileSystem, _ File) error { return fs.Rmdir("left/empty") }, []string{"left", "left/empty"}},
		{"move subtree", func(fs *MemoryFileSystem, _ File) error {
			return fs.Rename("left/nested", "right/moved", false)
		}, []string{"left", "left/nested", "left/nested/child", "right"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fs := NewMemoryFileSystem("Files")
			for _, directory := range []string{"left/empty", "left/nested/child", "right"} {
				if err := fs.AddDirectory(directory); err != nil {
					t.Fatal(err)
				}
			}
			if err := fs.AddFile("left/file", []byte("before")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Link("left/file", "right/alias"); err != nil {
				t.Fatal(err)
			}
			file, err := fs.Open("left/file", OpenFlags{Write: true})
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()

			paths := map[uint64]string{}
			for _, directory := range []string{"", "left", "left/empty", "left/nested", "left/nested/child", "right"} {
				attr, err := fs.Stat(directory)
				if err != nil {
					t.Fatal(err)
				}
				paths[attr.FileID] = directory
			}
			var notified []string
			remove := fs.RegisterDirectoryInvalidation(func(fileID uint64, _ DirectoryLeaseOwner) {
				notified = append(notified, paths[fileID])
			})
			defer remove()
			if err := test.change(fs, file); err != nil {
				t.Fatal(err)
			}
			slices.Sort(notified)
			notified = slices.Compact(notified)
			if !slices.Equal(notified, test.directories) {
				t.Fatalf("invalidated %q, want %q", notified, test.directories)
			}
			remove()
			if err := fs.AddFile("left/post-close", nil); err != nil {
				t.Fatal(err)
			}
			if len(notified) != len(test.directories) {
				t.Fatal("an unregistered listener received a mutation")
			}
		})
	}
}
