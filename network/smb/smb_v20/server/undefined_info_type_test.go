package server_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestUndefinedInfoTypes(t *testing.T) {
	_, port := startServer(t, server.Config{RequireSigning: true})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.CreateFile("hello.txt", fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkStatus := func(operation string, infoType uint8, err error, want nt_status.NT_STATUS) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("0x%08x", uint32(want))) {
			t.Errorf("%s InfoType %#x: got %v, want %s", operation, infoType, err, want)
		}
	}
	checkUndefinedTypes := func(id types.SMB2_FILEID) {
		t.Helper()
		for _, infoType := range []uint8{0, 5, 255} {
			_, err := c.QueryInfo(id, infoType, 0, 0)
			checkStatus("QUERY_INFO", infoType, err, nt_status.NT_STATUS_INVALID_PARAMETER)
			checkStatus("SET_INFO", infoType, c.SetInfo(id, infoType, 0, 0, []byte{0}), nt_status.NT_STATUS_INVALID_PARAMETER)
		}
	}
	checkUndefinedTypes(file)
	for _, infoType := range []uint8{commands.SMB2_0_INFO_SECURITY, commands.SMB2_0_INFO_QUOTA} {
		checkStatus("SET_INFO", infoType, c.SetInfo(file, infoType, 0, 0, []byte{0}), nt_status.NT_STATUS_NOT_SUPPORTED)
	}
	_, err = c.QueryInfo(file, commands.SMB2_0_INFO_SECURITY, 0, 0)
	checkStatus("QUERY_INFO", commands.SMB2_0_INFO_SECURITY, err, nt_status.NT_STATUS_NOT_SUPPORTED)
	checkStatus("SET_INFO", commands.SMB2_0_INFO_FILESYSTEM,
		c.SetInfo(file, commands.SMB2_0_INFO_FILESYSTEM, 0, 0, []byte{0}), nt_status.NT_STATUS_NOT_SUPPORTED)
	if err := c.CloseFile(file); err != nil {
		t.Fatal(err)
	}
	_, err = c.QueryInfo(file, 255, 0, 0)
	checkStatus("QUERY_INFO", 255, err, nt_status.NT_STATUS_FILE_CLOSED)
	checkStatus("SET_INFO", 255, c.SetInfo(file, 255, 0, 0, []byte{0}), nt_status.NT_STATUS_FILE_CLOSED)

	if err := c.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}
	pipe, err := c.CreateFile("srvsvc", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseFile(pipe)
	checkUndefinedTypes(pipe)
	_, err = c.QueryInfo(pipe, commands.SMB2_0_INFO_FILE, 0, 0)
	checkStatus("QUERY_INFO", commands.SMB2_0_INFO_FILE, err, nt_status.NT_STATUS_INVALID_DEVICE_REQUEST)
	checkStatus("SET_INFO", commands.SMB2_0_INFO_FILE,
		c.SetInfo(pipe, commands.SMB2_0_INFO_FILE, 0, 0, []byte{0}), nt_status.NT_STATUS_INVALID_DEVICE_REQUEST)
}
