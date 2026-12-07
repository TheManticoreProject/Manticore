package server

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/subcommands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestNtTransactRejectsDeviceIoctl(t *testing.T) {
	fs := NewMemoryFileSystem("FILES")
	if err := fs.AddFile("example.txt", []byte("test")); err != nil {
		t.Fatal(err)
	}
	_, client := fileServer(t, fs, false)
	fid, err := client.OpenFile("example.txt", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ,
		fileflags.FILE_OPEN, fileflags.FILE_NON_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseFile(fid)

	for _, tc := range []struct {
		name     string
		selector types.USHORT
		fid      uint16
		want     nt_status.NT_STATUS
	}{
		{name: "device IOCTL", selector: 0x0000, fid: uint16(fid), want: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "device IOCTL with flags byte set", selector: 0x0100, fid: uint16(fid), want: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "device IOCTL with invalid handle", selector: 0x0000, fid: 0xffff, want: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "filesystem control", selector: 0x0001, fid: uint16(fid), want: nt_status.NT_STATUS_SUCCESS},
		{name: "noncanonical true value", selector: 0x0080, fid: uint16(fid), want: nt_status.NT_STATUS_SUCCESS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup := commands.NewNtTransactIoctlSetup(fsctlGetCompression, tc.fid, false, 0)
			setup[3] = tc.selector
			if got := sendNtTransact(t, client, subcommands.NT_TRANSACT_IOCTL, setup, nil, nil); got != uint32(tc.want) {
				t.Errorf("setup selector 0x%04x returned 0x%08x, want %s", tc.selector, got, tc.want)
			}
		})
	}
}
