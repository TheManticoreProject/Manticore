package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"golang.org/x/sys/windows"
)

func TestNativeQuotaEnumeration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "quota.txt")
	if err := os.WriteFile(path, []byte("volume quota probe"), 0600); err != nil {
		t.Fatal(err)
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: fs})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}

	native := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryQuotaInformationFile")
	for _, tc := range []struct {
		name, path string
		options    uint32
	}{
		{"quota.txt", path, 0},
		{"", root, fileflags.FILE_DIRECTORY_FILE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var direct struct {
				_    [0]atomic.Uint64
				data [256]byte
			}
			var status windows.IO_STATUS_BLOCK
			result, _, _ := native.Call(f.Fd(), uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&direct.data[0])), 256, 1, 0, 0, 0, 1)
			runtime.KeepAlive(f)
			wantStatus := nt_status.NT_STATUS(result)
			if wantStatus == nt_status.NT_STATUS_INVALID_DEVICE_REQUEST || wantStatus == nt_status.NT_STATUS_NOT_IMPLEMENTED {
				wantStatus = nt_status.NT_STATUS_NOT_SUPPORTED
			}
			t.Logf("direct native quota status %s, %d bytes", wantStatus, status.Information)

			opened, err := c.CreateFile(tc.name, fileflags.FILE_READ_ATTRIBUTES, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, tc.options)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(opened)
			if wantStatus == nt_status.NT_STATUS_SUCCESS || wantStatus == nt_status.NT_STATUS_NOT_SUPPORTED {
				wantShort := wantStatus
				if wantShort == nt_status.NT_STATUS_SUCCESS {
					wantShort = nt_status.NT_STATUS_BUFFER_TOO_SMALL
				}
				short := quotaTestReply(t, c, opened, 0, quotaRequest(1, 0, nil, nil, 0))
				if got := nt_status.NT_STATUS(short.Header.Status); got != wantShort {
					t.Errorf("zero-length quota query returned %s, want %s", got, wantShort)
				}
			}
			reply := quotaTestReply(t, c, opened, 256, quotaRequest(1, 1, nil, nil, 0))
			if got := nt_status.NT_STATUS(reply.Header.Status); got != wantStatus {
				t.Fatalf("held-open quota response %s, want native %s", got, wantStatus)
			}
			if !wantStatus.IsSuccess() {
				return
			}
			if status.Information < 48 || status.Information > uintptr(len(direct.data)) {
				t.Fatalf("native returned %d bytes", status.Information)
			}
			sidLength := binary.LittleEndian.Uint32(direct.data[4:8])
			if uint64(sidLength)+40 > uint64(status.Information) {
				t.Fatalf("native returned invalid SID length %d", sidLength)
			}
			want := direct.data[40 : 40+sidLength]
			answer, ok := reply.Command.(*commands.QueryInfoResponse)
			if !ok || len(answer.OutputBuffer) != 40+len(want) || !bytes.Equal(answer.OutputBuffer[40:], want) {
				t.Fatal("wire response and direct query returned different quota SIDs")
			}
		})
	}
}
