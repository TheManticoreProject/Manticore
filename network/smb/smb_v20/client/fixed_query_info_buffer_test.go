package client

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestQueryInfoFixedFileClassCredit(t *testing.T) {
	tests := []struct {
		name        string
		infoType    uint8
		class       uint8
		outputBytes uint32
		charge      uint16
	}{
		{"basic", commands.SMB2_0_INFO_FILE, uint8(infoclass.FileBasicInformation), 40, 1},
		{"standard", commands.SMB2_0_INFO_FILE, uint8(infoclass.FileStandardInformation), 24, 1},
		{"network open", commands.SMB2_0_INFO_FILE, uint8(infoclass.FileNetworkOpenInformation), 56, 1},
		{"all", commands.SMB2_0_INFO_FILE, uint8(infoclass.FileAllInformation), 127 << 16, 127},
		{"filesystem attributes", commands.SMB2_0_INFO_FILESYSTEM, uint8(infoclass.FileFsAttributeInformation), 127 << 16, 127},
		{"security", commands.SMB2_0_INFO_SECURITY, 0, 127 << 16, 127},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reply := commands.NewQueryInfoResponse()
			reply.OutputBuffer = bytes.Repeat([]byte{0xab}, int(min(tt.outputBytes, 128)))
			raw := cannedResponse(t, reply, 0, 0x5, 0x99)
			binary.LittleEndian.PutUint16(raw[14:16], 1) // CreditResponse
			ft := &fakeTransport{responses: [][]byte{raw}}
			c := withConnectedTree(ft)
			c.Connection.Dialect = dialects.SMB2_DIALECT_3_1_1
			c.Connection.Server.MaxTransactSize = 8 << 20
			c.Connection.Credits = 127

			got, err := c.QueryInfo(types.SMB2_FILEID{Persistent: 1}, tt.infoType, tt.class, 0)
			if err != nil || !bytes.Equal(got, reply.OutputBuffer) {
				t.Fatalf("QueryInfo returned % x, err=%v", got, err)
			}
			req := message.NewMessage()
			if _, err := req.Unmarshal(ft.sent[0]); err != nil {
				t.Fatal(err)
			}
			query := req.Command.(*commands.QueryInfoRequest)
			if uint32(query.OutputBufferLength) != tt.outputBytes || req.Header.CreditCharge != tt.charge {
				t.Errorf("query requested %d bytes with charge %d, want %d bytes with charge %d", query.OutputBufferLength, req.Header.CreditCharge, tt.outputBytes, tt.charge)
			}
			if want := 127 - tt.charge + 1; c.Connection.Credits != want {
				t.Errorf("remaining credits = %d, want %d", c.Connection.Credits, want)
			}
		})
	}
}

func TestCreateQueryInfoCloseFixedFileClassCredit(t *testing.T) {
	want := bytes.Repeat([]byte{0xab}, 24)
	ft := &fakeTransport{responses: [][]byte{createQueryCloseResponse(t, want)}}
	c := withConnectedTree(ft)
	c.Connection.Dialect = dialects.SMB2_DIALECT_3_1_1
	c.Connection.Server.MaxTransactSize = 8 << 20
	c.Connection.Credits = 127

	got, operationErr := c.CreateQueryInfoClose("file.txt", 0x80, 7, 1, 0,
		commands.SMB2_0_INFO_FILE, uint8(infoclass.FileStandardInformation), 0)
	if len(ft.sent) != 1 {
		t.Fatalf("sent %d frames, want 1, err=%v", len(ft.sent), operationErr)
	}
	reqs, err := message.UnmarshalCompound(ft.sent[0])
	if err != nil || len(reqs) != 3 {
		t.Fatalf("parsed %d requests, want 3, err=%v", len(reqs), err)
	}
	query := reqs[1].Command.(*commands.QueryInfoRequest)
	if query.OutputBufferLength != 24 || reqs[1].Header.CreditCharge != 1 || reqs[2].Header.MessageId != 2 {
		t.Errorf("query requested %d bytes with charge %d and CLOSE MessageId %d, want 24 bytes, charge 1 and CLOSE MessageId 2",
			query.OutputBufferLength, reqs[1].Header.CreditCharge, reqs[2].Header.MessageId)
	}
	if operationErr != nil || !bytes.Equal(got, want) {
		t.Errorf("compound returned % x, err=%v", got, operationErr)
	}
}
