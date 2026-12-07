package server_test

import (
	"bytes"
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDirectTCPSingleReadLimit(t *testing.T) {
	const (
		configuredMaxRead = 1 << 24
		signedMaxRead     = 0xffffff - 64 - 16
		encryptedMaxRead  = signedMaxRead - 52
	)
	data := bytes.Repeat([]byte{0x5a}, configuredMaxRead)
	for _, tc := range []struct {
		name      string
		dialect   dialects.Dialect
		encrypted bool
		wantMax   uint32
	}{
		{"signed SMB 2.1", dialects.SMB2_DIALECT_2_1_0, false, signedMaxRead},
		{"signed SMB 3.1.1 with cipher", dialects.SMB2_DIALECT_3_1_1, false, encryptedMaxRead},
		{"encrypted SMB 3.1.1", dialects.SMB2_DIALECT_3_1_1, true, encryptedMaxRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := smb1.NewMemoryFileSystem("FILES")
			if err := store.AddFile("payload.bin", data); err != nil {
				t.Fatal(err)
			}
			config := server.Config{RequireSigning: true, RequireEncryption: tc.encrypted, MaxReadSize: configuredMaxRead}
			port := serveTestShare(t, config, &server.Share{Name: "files", FS: store})
			c, err := dial(t, port, tc.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			c.Transport.SetTimeout(10 * time.Second)
			if got := c.Connection.Server.MaxReadSize; got != tc.wantMax {
				t.Errorf("NEGOTIATE advertised MaxReadSize %d, want %d", got, tc.wantMax)
			}

			grant := c.NewRequest(commands.NewEchoRequest())
			grant.Header.Credit = 512
			if _, err := c.SendUnrelatedCompound([]*message.Message{grant, c.NewRequest(commands.NewEchoRequest())}); err != nil {
				t.Fatal(err)
			}

			read := func(id types.SMB2_FILEID, size uint32, want nt_status.NT_STATUS) []byte {
				t.Helper()
				req := commands.NewReadRequest()
				req.FileId, req.Length = id, size
				msg := c.NewRequest(req)
				msg.Header.Credit = 512
				if tc.encrypted {
					wire, err := msg.Marshal()
					if err != nil {
						t.Fatal(err)
					}
					wire, err = security.Encrypt(c.Connection.Cipher, c.Session.EncryptionKey, c.Session.SessionId, msg.Header.MessageId+(1<<62), wire)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := c.Transport.Send(wire); err != nil {
						t.Fatal(err)
					}
				} else {
					asyncLockSend(t, c, msg)
				}
				replies := asyncLockReadFrame(t, c)
				if len(replies) != 1 {
					t.Fatalf("READ %d returned %d responses, want one", size, len(replies))
				}
				replyHeader := replies[0].header
				if replyHeader.MessageId != msg.Header.MessageId || replyHeader.Flags.IsSigned() == tc.encrypted {
					t.Fatalf("unexpected response header to READ %d: %+v", size, replyHeader)
				}
				if got := nt_status.NT_STATUS(replyHeader.Status); got != want {
					t.Errorf("READ %d status %s, want %s", size, got, want)
					return nil
				}
				if !want.IsSuccess() {
					return nil
				}
				var reply commands.ReadResponse
				if _, err := reply.Unmarshal(replies[0].body); err != nil {
					t.Fatal(err)
				}
				return reply.Data
			}

			if err := c.TreeConnect("IPC$"); err != nil {
				t.Fatal(err)
			}
			pipe := byteRangeOpen(t, c, "srvsvc", fileflags.FILE_READ_DATA)
			read(pipe, tc.wantMax, nt_status.NT_STATUS_SUCCESS)
			read(pipe, tc.wantMax+1, nt_status.NT_STATUS_INVALID_PARAMETER)
			if err := c.CloseFile(pipe); err != nil {
				t.Fatal(err)
			}
			if err := c.TreeConnect("files"); err != nil {
				t.Fatal(err)
			}
			id := byteRangeOpen(t, c, "payload.bin", fileflags.FILE_READ_DATA)
			if got := read(id, tc.wantMax, nt_status.NT_STATUS_SUCCESS); !bytes.Equal(got, data[:tc.wantMax]) {
				t.Errorf("READ returned %d bytes, want %d bytes of file content", len(got), tc.wantMax)
			}
			read(id, tc.wantMax+1, nt_status.NT_STATUS_INVALID_PARAMETER)
			if err := c.Echo(); err != nil {
				t.Fatalf("ECHO after oversized READ: %v", err)
			}
		})
	}
}
