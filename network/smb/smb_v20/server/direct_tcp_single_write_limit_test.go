package server_test

import (
	"bytes"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDirectTCPSingleWriteLimit(t *testing.T) {
	const (
		configuredMaxWrite = 1 << 24
		signedMaxWrite     = 0xffffff - 64 - 48
		encryptedMaxWrite  = signedMaxWrite - 52
	)
	for _, tc := range []struct {
		name      string
		dialect   dialects.Dialect
		encrypted bool
		wantMax   uint32
	}{
		{"signed SMB 2.1", dialects.SMB2_DIALECT_2_1_0, false, signedMaxWrite},
		{"signed SMB 3.1.1 with cipher", dialects.SMB2_DIALECT_3_1_1, false, encryptedMaxWrite},
		{"encrypted SMB 3.1.1", dialects.SMB2_DIALECT_3_1_1, true, encryptedMaxWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := smb1.NewMemoryFileSystem("FILES")
			if err := store.AddFile("payload.bin", nil); err != nil {
				t.Fatal(err)
			}
			config := server.Config{
				RequireSigning: true, RequireEncryption: tc.encrypted, MaxWriteSize: configuredMaxWrite,
				Pipes: maximalAccessTestHandler{session: maximalAccessTestPipe{}},
			}
			port := serveTestShare(t, config, &server.Share{Name: "files", FS: store})
			c, err := dial(t, port, tc.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			c.Transport.SetTimeout(10 * time.Second)
			if got := c.Connection.Server.MaxWriteSize; got != tc.wantMax {
				t.Errorf("NEGOTIATE advertised MaxWriteSize %d, want %d", got, tc.wantMax)
			}
			id := byteRangeOpen(t, c, "payload.bin", fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA)
			grant := c.NewRequest(commands.NewEchoRequest())
			grant.Header.Credit = 512
			if _, err := c.SendUnrelatedCompound([]*message.Message{grant, c.NewRequest(commands.NewEchoRequest())}); err != nil {
				t.Fatal(err)
			}

			data := bytes.Repeat([]byte{0x5a}, int(tc.wantMax)+1)
			data[len(data)-1] = 0xa5
			for _, size := range []uint32{tc.wantMax, tc.wantMax + 1} {
				if written, err := c.WriteFile(id, 0, data[:size]); err != nil || written != size {
					t.Fatalf("WriteFile size %d wrote %d bytes: %v", size, written, err)
				}
			}
			if got, err := c.ReadFile(id, 0, tc.wantMax+1); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("read-back returned %d bytes, want %d bytes of written data, error %v", len(got), len(data), err)
			}

			// A cipher-capable connection can send a signed over-limit WRITE
			// that still fits in Direct TCP, so exercise both server guards.
			if tc.dialect == dialects.SMB2_DIALECT_3_1_1 && !tc.encrypted {
				for _, handle := range []struct{ share, name string }{{"files", "payload.bin"}, {"IPC$", "testpipe"}} {
					if err := c.TreeConnect(handle.share); err != nil {
						t.Fatal(err)
					}
					open := byteRangeOpen(t, c, handle.name, fileflags.FILE_WRITE_DATA)
					grant := c.NewRequest(commands.NewEchoRequest())
					grant.Header.Credit = 512
					if _, err := c.SendUnrelatedCompound([]*message.Message{grant, c.NewRequest(commands.NewEchoRequest())}); err != nil {
						t.Fatal(err)
					}
					write := commands.NewWriteRequest()
					write.FileId, write.Data = open, data
					request := c.NewRequest(write)
					asyncLockSend(t, c, request)
					replies := asyncLockReadFrame(t, c)
					if len(replies) != 1 || replies[0].header.MessageId != request.Header.MessageId ||
						!replies[0].header.Flags.IsSigned() {
						t.Fatalf("%s WRITE did not receive its signed response", handle.share)
					}
					if got := nt_status.NT_STATUS(replies[0].header.Status); got != nt_status.NT_STATUS_INVALID_PARAMETER {
						t.Errorf("%s one-byte-over WRITE status %s, want NT_STATUS_INVALID_PARAMETER", handle.share, got)
					}
					if err := c.CloseFile(open); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := c.Echo(); err != nil {
				t.Fatalf("ECHO after WRITE: %v", err)
			}
		})
	}
}
