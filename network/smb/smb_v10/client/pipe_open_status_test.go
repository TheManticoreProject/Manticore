package client_test

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestOpenFileRetainsPipeNotAvailableStatus(t *testing.T) {
	raw := marshalResponse(t, commands.NewNtCreateAndxResponse())
	binary.LittleEndian.PutUint32(raw[5:9], uint32(nt_status.NT_STATUS_PIPE_NOT_AVAILABLE))
	binary.LittleEndian.PutUint16(raw[10:12], flags2.FLAGS2_NT_STATUS_ERROR_CODES)
	tr := &capturingTransport{response: raw}
	_, err := newSessionClient(tr).OpenFile(`\winreg`, 0xc0000000, 3, 1, 0)
	var status interface{ NTStatus() nt_status.NT_STATUS }
	if !errors.As(err, &status) || status.NTStatus() != nt_status.NT_STATUS_PIPE_NOT_AVAILABLE {
		t.Fatalf("OpenFile error = %v, want structured PIPE_NOT_AVAILABLE", err)
	}

	binary.LittleEndian.PutUint32(raw[5:9], 0x00020001) // ERRDOS / ERRbadfile
	binary.LittleEndian.PutUint16(raw[10:12], 0)
	_, err = newSessionClient(tr).OpenFile(`\winreg`, 0xc0000000, 3, 1, 0)
	if err == nil || errors.As(err, &status) {
		t.Fatalf("OpenFile error = %v, want legacy SMB error without an NT status", err)
	}
}
