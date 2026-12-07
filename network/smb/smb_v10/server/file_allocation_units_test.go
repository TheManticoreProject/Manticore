package server

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestRegularFileAllocationMatchesVolumeUnits(t *testing.T) {
	root := t.TempDir()
	data := bytes.Repeat([]byte{0x5a}, 5000)
	if err := os.WriteFile(filepath.Join(root, "regular"), data, 0600); err != nil {
		t.Fatal(err)
	}
	local, err := NewLocalFileSystem(root, "LOCAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	memory := NewMemoryFileSystem("MEMORY")
	if err := memory.AddFile("regular", data); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name string
		fs   FileSystem
	}{
		{"local", local},
		{"memory", memory},
	} {
		t.Run(test.name, func(t *testing.T) {
			volume, err := test.fs.VolumeInfo()
			if err != nil {
				t.Fatal(err)
			}
			unit := int64(volume.SectorsPerAllocationUnit) * int64(volume.BytesPerSector)
			if unit <= 0 {
				t.Fatalf("invalid allocation unit %d", unit)
			}

			check := func(name string, attr FileAttr, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if attr.Size != int64(len(data)) || attr.AllocationSize%unit != 0 {
					t.Errorf("%s: EOF=%d allocation=%d, want EOF=%d and allocation in %d-byte units",
						name, attr.Size, attr.AllocationSize, len(data), unit)
				}
				if test.fs == memory && attr.AllocationSize != 2*unit {
					t.Errorf("%s: virtual allocation=%d, want %d", name, attr.AllocationSize, 2*unit)
				}
			}

			attr, err := test.fs.Stat("regular")
			check("path query", attr, err)
			f, err := test.fs.Open("regular", OpenFlags{Read: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			attr, err = f.Stat()
			check("open query", attr, err)
			entries, err := test.fs.ReadDir("", "regular")
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("listing has %d matches, want 1", len(entries))
			}
			check("directory entry", entries[0].Attr, nil)
		})
	}
}

func TestLocalAllocationWithoutNativeBlockCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regular")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		size       int64
		allocation int64
	}{
		{0, 0},
		{5000, 8192},
		{math.MaxInt64, math.MaxInt64 - 4095},
	} {
		attr := attrOf(info.Name(), fileInfoAllocationFixture{FileInfo: info, size: test.size})
		if attr.Size != test.size || attr.AllocationSize != test.allocation {
			t.Errorf("portable metadata: EOF=%d allocation=%d, want %d and %d",
				attr.Size, attr.AllocationSize, test.size, test.allocation)
		}
	}
}

type fileInfoAllocationFixture struct {
	os.FileInfo
	size int64
	stat any
}

func (f fileInfoAllocationFixture) Size() int64 { return f.size }

func (f fileInfoAllocationFixture) Sys() any { return f.stat }
