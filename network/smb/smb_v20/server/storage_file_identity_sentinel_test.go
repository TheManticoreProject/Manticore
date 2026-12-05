package server

import (
	"encoding/binary"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestExtendedDirectoryFileIdentitySentinels(t *testing.T) {
	tests := []struct {
		name string
		id   uint64
		high uint64
	}{
		{"unavailable", ^uint64(0), ^uint64(0)},
		{"unsupported", 0, 0},
		{"supported", 34, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			attrs := smb1.FileAttr{Name: "entry", FileID: test.id}
			entry := encodeDirectoryEntry(uint8(infoclass.FileIdExtdDirectoryInformation), attrs)
			var decoded filesystem.FileIdExtdDirectoryInformation
			if err := decoded.Unmarshal(entry); err != nil {
				t.Fatal(err)
			}
			lo := binary.LittleEndian.Uint64(decoded.FileId[:8])
			hi := binary.LittleEndian.Uint64(decoded.FileId[8:])
			if lo != test.id || hi != test.high {
				t.Fatalf("extended ID = %016x%016x, want %016x%016x", hi, lo, test.high, test.id)
			}
		})
	}
}
