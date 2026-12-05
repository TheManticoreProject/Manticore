package server

import (
	"encoding/binary"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestDirectoryListingIncludesOnlyFileDataSizes(t *testing.T) {
	for _, class := range []infoclass.FileInformationClass{
		infoclass.FileDirectoryInformation,
		infoclass.FileFullDirectoryInformation,
		infoclass.FileBothDirectoryInformation,
		infoclass.FileIdBothDirectoryInformation,
		infoclass.FileIdFullDirectoryInformation,
		infoclass.FileIdExtdDirectoryInformation,
	} {
		for _, isDir := range []bool{false, true} {
			const eof, alloc = 4096, 8192
			entry := encodeDirectoryEntry(uint8(class), smb1.FileAttr{
				Name: "item", IsDir: isDir, Size: eof, AllocationSize: alloc,
			})
			if len(entry) < 56 {
				t.Fatalf("class %d short directory entry: %d bytes", class, len(entry))
			}
			wantEOF, wantAlloc := uint64(eof), uint64(alloc)
			if isDir {
				wantEOF, wantAlloc = 0, 0
			}
			if gotEOF, gotAlloc := binary.LittleEndian.Uint64(entry[40:48]), binary.LittleEndian.Uint64(entry[48:56]); gotEOF != wantEOF || gotAlloc != wantAlloc {
				t.Errorf("class %d directory=%v sizes = %d, %d, want %d, %d", class, isDir, gotEOF, gotAlloc, wantEOF, wantAlloc)
			}
		}
	}
}
