package server

import (
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestQueryInfoHandlerComparesWideOutputLength(t *testing.T) {
	store := smb1.NewMemoryFileSystem("FILES")
	if err := store.AddFile("example.txt", []byte("example")); err != nil {
		t.Fatal(err)
	}
	file, err := store.Open("example.txt", smb1.OpenFlags{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	session := &Session{}
	tree := &Tree{Share: &Share{Name: "files", FS: store}}
	open := &Open{id: 1, persistent: 2, session: session, tree: tree, file: file}

	// The connection's credit window normally caps this much lower. Test the
	// handler's response length comparison separately with an allowed uint32.
	const outputLength uint32 = 1 << 31
	conn := &Connection{
		opens:           map[uint64]*Open{open.id: open},
		capabilities:    capabilities.SMB2_GLOBAL_CAP_LARGE_MTU,
		maxTransactSize: outputLength,
	}
	query := commands.NewQueryInfoRequest()
	query.FileId, query.InfoType = open.fileID(), commands.SMB2_0_INFO_FILE
	query.FileInfoClass = uint8(infoclass.FileInternalInformation)
	query.OutputBufferLength = outputLength
	r := &request{header: header.NewHeader(), command: query, session: session, tree: tree}
	r.header.CreditCharge = uint16(outputLength >> 16)
	resp := &response{}
	if status := conn.queryInfo(r, resp); !status.IsSuccess() {
		t.Fatalf("allowed output length %#x: %s", outputLength, status)
	}
	answer, ok := resp.command.(*commands.QueryInfoResponse)
	if !ok || len(answer.OutputBuffer) != 8 {
		t.Fatalf("expected an eight-byte file index, got %+v", resp.command)
	}
}
