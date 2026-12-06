package server_test

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestQuotaQueryValidation(t *testing.T) {
	_, port := startServer(t, server.Config{RequireSigning: true})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, id types.SMB2_FILEID, input []byte, want nt_status.NT_STATUS) {
		t.Helper()
		req := commands.NewQueryInfoRequest()
		req.InfoType = commands.SMB2_0_INFO_QUOTA
		req.FileId = id
		req.OutputBufferLength = 4096
		req.Input = input
		replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
		if err != nil {
			t.Fatal(err)
		}
		if got := nt_status.NT_STATUS(replies[0].Header.Status); got != want {
			t.Errorf("QUERY_INFO quota status %s, want %s", got, want)
		}
	}
	quota := func(listLength, startLength, startOffset uint32, tail []byte) []byte {
		header := make([]byte, 16)
		header[0], header[1], header[2] = 2, 255, 7 // Nonzero booleans and ignored reserved byte.
		binary.LittleEndian.PutUint32(header[4:8], listLength)
		binary.LittleEndian.PutUint32(header[8:12], startLength)
		binary.LittleEndian.PutUint32(header[12:16], startOffset)
		return append(header, tail...)
	}
	entry := func(next, sidLength uint32, sid []byte) []byte {
		wire := binary.LittleEndian.AppendUint32(nil, next)
		wire = binary.LittleEndian.AppendUint32(wire, sidLength)
		return append(wire, sid...)
	}
	sid := []byte{1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0} // S-1-1-0
	badRevision := append([]byte{2}, sid[1:]...)
	countBeyondLimit := append([]byte{1, 16}, make([]byte, 70)...)
	one := entry(0, 12, sid)
	padded := append(entry(24, 12, sid), 1, 2, 3, 4)
	two := append(append([]byte(nil), padded...), one...)
	invalid := nt_status.NT_STATUS_INVALID_PARAMETER
	unsupported := nt_status.NT_STATUS_NOT_SUPPORTED
	for _, tc := range []struct {
		name string
		wire []byte
		want nt_status.NT_STATUS
	}{
		{"missing header", nil, invalid},
		{"truncated header", make([]byte, 15), invalid},
		{"enumeration", quota(0, 0, 0, nil), unsupported},
		{"unchecked tail", quota(0, 0, 0, []byte{1}), invalid},
		{"missing list", quota(20, 0, 0, nil), invalid},
		{"undeclared list tail", quota(20, 0, 0, two), invalid},
		{"oversize list", quota(0xffffffff, 0, 0, one), invalid},
		{"truncated list entry", quota(7, 0, 0, one[:7]), invalid},
		{"single SID list ignores start", quota(20, 0xffffffff, 0xffffffff, one), unsupported},
		{"two entries with ignored padding", quota(44, 0, 0, two), unsupported},
		{"final entry with ignored padding", quota(24, 0, 0, append(append([]byte(nil), one...), 1, 2, 3, 4)), unsupported},
		{"misaligned next entry", quota(41, 0, 0, append(entry(21, 12, sid), append([]byte{0}, one...)...)), invalid},
		{"next entry overlaps SID", quota(36, 0, 0, append(entry(16, 12, sid)[:16], one...)), invalid},
		{"next entry outside list", quota(20, 0, 0, entry(0xfffffffc, 12, sid)), invalid},
		{"next entry missing", quota(20, 0, 0, entry(20, 12, sid)), invalid},
		{"later entry truncated SID", quota(43, 0, 0, two[:43]), invalid},
		{"shorter SID length than count", quota(16, 0, 0, entry(0, 8, sid[:8])), invalid},
		{"longer SID length than count", quota(24, 0, 0, entry(0, 16, append(append([]byte(nil), sid...), make([]byte, 4)...))), invalid},
		{"oversize SID length", quota(20, 0, 0, entry(0, 0xffffffff, sid)), invalid},
		{"revision other than one", quota(20, 0, 0, entry(0, 12, badRevision)), invalid},
		{"too many SID subauthorities", quota(80, 0, 0, entry(0, 72, countBeyondLimit)), invalid},
		{"start SID", quota(0, 12, 0, sid), unsupported},
		{"start SID with offset", quota(0, 12, 4, append(make([]byte, 4), sid...)), unsupported},
		{"start SID with trailing padding", quota(0, 12, 0, append(append([]byte(nil), sid...), 1, 2, 3, 4)), unsupported},
		{"start offset without SID", quota(0, 0, 1, nil), invalid},
		{"start SID past end", quota(0, 12, 1, sid), invalid},
		{"start SID beyond 32 bit", quota(0, 16, 0xfffffffc, sid), invalid},
		{"start SID bad revision", quota(0, 12, 0, badRevision), invalid},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, file, tc.wire, tc.want) })
	}

	if err := c.CloseFile(file); err != nil {
		t.Fatal(err)
	}
	check(t, file, nil, nt_status.NT_STATUS_FILE_CLOSED)
	if err := c.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}
	pipe, err := c.CreateFile("srvsvc", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(pipe)
	check(t, pipe, nil, nt_status.NT_STATUS_INVALID_DEVICE_REQUEST)
}
