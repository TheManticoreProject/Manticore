package commands_test

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
)

func TestNtCreateDecodesWindowsExtendedWordCount(t *testing.T) {
	// Windows sends 100 parameter octets even though WordCount reports 42.
	var wire [103]byte
	wire[0] = 0x2a
	wire[1] = 0xff
	binary.LittleEndian.PutUint16(wire[6:8], 7)
	binary.LittleEndian.PutUint64(wire[85:93], 0x1122334455667788)
	binary.LittleEndian.PutUint32(wire[93:97], 0x001f01ff)
	binary.LittleEndian.PutUint32(wire[97:101], 0x00120089)

	for _, wordCount := range []byte{0x2a, 0x32} {
		wire[0] = wordCount
		reply := commands.NewNtCreateAndxResponse()
		if _, err := reply.Unmarshal(wire[:]); err != nil {
			t.Errorf("decode WordCount %#02x: %v", wordCount, err)
			continue
		}
		if !reply.Extended || reply.FID != 7 || reply.FileId != 0x1122334455667788 ||
			reply.MaximalAccessRights != 0x001f01ff || reply.GuestMaximalAccessRights != 0x00120089 {
			t.Errorf("WordCount %#02x lost extended fields: extended=%t, FID=%d, FileId=%#x, rights=%#x/%#x",
				wordCount, reply.Extended, reply.FID, reply.FileId, reply.MaximalAccessRights, reply.GuestMaximalAccessRights)
		}
	}
}
