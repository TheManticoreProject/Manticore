package server

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/subcommands"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestNtTransactIoctlUndefinedControl(t *testing.T) {
	fs := NewMemoryFileSystem("FILES")
	if err := fs.AddFile("example.txt", []byte("test")); err != nil {
		t.Fatal(err)
	}
	_, client := fileServer(t, fs, false)
	fid, err := client.OpenFile("example.txt", fileflags.GENERIC_READ|fileflags.GENERIC_WRITE,
		fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, fileflags.FILE_NON_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseFile(fid)

	const setCompression = 0x0009c040
	for _, tc := range []struct {
		name  string
		code  uint32
		input []byte
		want  nt_status.NT_STATUS
	}{
		{name: "undefined zero code", code: 0, want: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "undefined nonzero code", code: 0xffffffff, want: nt_status.NT_STATUS_NOT_SUPPORTED},
		{name: "supported filesystem control", code: fsctlGetCompression, want: nt_status.NT_STATUS_SUCCESS},
		{name: "defined filesystem control", code: setCompression, input: []byte{1, 0}, want: nt_status.NT_STATUS_INVALID_DEVICE_REQUEST},
		{name: "defined SMB control", code: subcommands.FSCTL_SRV_REQUEST_RESUME_KEY, want: nt_status.NT_STATUS_INVALID_DEVICE_REQUEST},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup := commands.NewNtTransactIoctlSetup(tc.code, uint16(fid), true, 0)
			if got := sendNtTransact(t, client, subcommands.NT_TRANSACT_IOCTL, setup, nil, tc.input); got != uint32(tc.want) {
				t.Errorf("FSCTL 0x%08x returned 0x%08x, want %s", tc.code, got, tc.want)
			}
		})
	}

	t.Run("undefined control with invalid FID", func(t *testing.T) {
		setup := commands.NewNtTransactIoctlSetup(0, 0xffff, true, 0)
		if got := sendNtTransact(t, client, subcommands.NT_TRANSACT_IOCTL, setup, nil, nil); got != uint32(nt_status.NT_STATUS_NOT_SUPPORTED) {
			t.Errorf("undefined FSCTL with an invalid FID returned 0x%08x, want NOT_SUPPORTED", got)
		}
	})
	t.Run("defined control with invalid FID", func(t *testing.T) {
		setup := commands.NewNtTransactIoctlSetup(fsctlGetCompression, 0xffff, true, 0)
		if got := sendNtTransact(t, client, subcommands.NT_TRANSACT_IOCTL, setup, nil, nil); got != uint32(nt_status.NT_STATUS_SMB_BAD_FID) {
			t.Errorf("defined FSCTL with an invalid FID returned 0x%08x, want SMB_BAD_FID", got)
		}
	})
}
