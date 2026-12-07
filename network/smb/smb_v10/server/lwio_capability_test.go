package server

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/subcommands"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestNegotiateAdvertisesLWIO(t *testing.T) {
	t.Run("non-extended security", func(t *testing.T) {
		_, addr := serverWithAccount(t, SigningDisabled, nil)
		negotiated := negotiateWithoutExtendedSecurity(t, dialServer(t, addr))
		if negotiated.capabilities&uint32(capabilities.CAP_LWIO) == 0 {
			t.Errorf("NEGOTIATE capabilities 0x%08x lack CAP_LWIO", negotiated.capabilities)
		}
	})

	t.Run("extended security and FSCTL", func(t *testing.T) {
		fs := NewMemoryFileSystem("FILES")
		if err := fs.AddFile("example.txt", []byte("test")); err != nil {
			t.Fatal(err)
		}
		_, client := fileServer(t, fs, false)
		if caps := client.Connection.Server.Capabilities; caps&capabilities.CAP_LWIO == 0 {
			t.Errorf("NEGOTIATE capabilities 0x%08x lack CAP_LWIO", uint32(caps))
		}

		fid, err := client.OpenFile("example.txt", fileflags.GENERIC_READ|fileflags.GENERIC_WRITE, fileflags.FILE_SHARE_READ,
			fileflags.FILE_OPEN, fileflags.FILE_NON_DIRECTORY_FILE)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseFile(fid)

		const fsctlSetCompression = 0x0009c040 // [MS-FSCC] 2.3
		for _, tc := range []struct {
			code  uint32
			input []byte
			want  nt_status.NT_STATUS
		}{
			{code: fsctlGetCompression, want: nt_status.NT_STATUS_SUCCESS},
			{code: fsctlSetCompression, input: []byte{1, 0}, want: nt_status.NT_STATUS_INVALID_DEVICE_REQUEST},
		} {
			setup := commands.NewNtTransactIoctlSetup(tc.code, uint16(fid), true, 0)
			got := sendNtTransact(t, client, subcommands.NT_TRANSACT_IOCTL, setup, nil, tc.input)
			if got != uint32(tc.want) {
				t.Errorf("FSCTL 0x%08x status = 0x%08x, want %s", tc.code, got, tc.want)
			}
		}
	})
}
