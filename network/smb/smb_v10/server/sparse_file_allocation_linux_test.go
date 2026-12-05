package server

import (
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLocalAllocationReportsSparseBlocks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sparse")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	const logicalSize = 4 << 20
	if err := f.Truncate(logicalSize); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("allocated"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	native := info.Sys().(*syscall.Stat_t).Blocks * 512
	if native >= logicalSize {
		t.Skip("test filesystem did not create a sparse file")
	}
	fs, err := NewLocalFileSystem(root, "LOCAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	volume, err := fs.VolumeInfo()
	if err != nil {
		t.Fatal(err)
	}
	unit := int64(volume.SectorsPerAllocationUnit) * int64(volume.BytesPerSector)
	want := (native + unit - 1) / unit * unit
	attr, err := fs.Stat("sparse")
	if err != nil {
		t.Fatal(err)
	}
	if attr.Size != logicalSize || attr.AllocationSize != want {
		t.Errorf("sparse EOF=%d allocation=%d, want %d and %d", attr.Size, attr.AllocationSize, logicalSize, want)
	}
}

func TestLocalAllocationBoundsNativeBlockCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regular")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	const logicalSize = 4096
	attr := attrOf(info.Name(), fileInfoAllocationFixture{
		FileInfo: info,
		size:     logicalSize,
		stat:     &syscall.Stat_t{Blocks: math.MaxInt64/512 + 1},
	})
	if attr.Size != logicalSize || attr.AllocationSize != math.MaxInt64-4095 {
		t.Errorf("native metadata: EOF=%d allocation=%d, want %d and %d",
			attr.Size, attr.AllocationSize, logicalSize, int64(math.MaxInt64-4095))
	}
}
