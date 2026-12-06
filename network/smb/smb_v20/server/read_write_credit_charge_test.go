package server_test

import (
	"bytes"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestReadWriteCreditChargeOnDiskAndPipe(t *testing.T) {
	const singleCredit = 1 << 16
	initial := bytes.Repeat([]byte{0x41}, singleCredit+1)
	replacement := bytes.Repeat([]byte{0x42}, singleCredit+1)
	for _, handle := range []struct{ share, name string }{{"files", "payload.bin"}, {"IPC$", "testpipe"}} {
		for _, operation := range []string{"READ", "WRITE"} {
			t.Run(handle.share+"/"+operation, func(t *testing.T) {
				store := smb1.NewMemoryFileSystem("FILES")
				if err := store.AddFile("payload.bin", initial); err != nil {
					t.Fatal(err)
				}
				config := server.Config{
					RequireSigning: true,
					Pipes:          maximalAccessTestHandler{session: creditTestPipe{answer: initial}},
				}
				port := serveTestShare(t, config, &server.Share{Name: "files", FS: store})
				c, err := dial(t, port, dialects.SMB2_DIALECT_2_1_0, "Passw0rd!")
				if err != nil {
					t.Fatal(err)
				}
				if err := c.TreeConnect(handle.share); err != nil {
					t.Fatal(err)
				}
				id := byteRangeOpen(t, c, handle.name, fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA)

				send := func(command command_interface.CommandInterface, charge uint16, want nt_status.NT_STATUS) lockWireReply {
					t.Helper()
					msg := c.NewRequest(command)
					// Keep the next MessageId consistent with the overridden wire charge.
					c.Connection.MessageId -= uint64(max(msg.Header.CreditCharge, 1))
					c.Connection.MessageId += uint64(max(charge, 1))
					msg.Header.CreditCharge = charge
					asyncLockSend(t, c, msg)
					replies := asyncLockReadFrame(t, c)
					if len(replies) != 1 || replies[0].header.MessageId != msg.Header.MessageId ||
						!replies[0].header.Flags.IsSigned() {
						t.Fatalf("expected one signed response to MessageId %d", msg.Header.MessageId)
					}
					reply := replies[0]
					if got := nt_status.NT_STATUS(reply.header.Status); got != want {
						t.Errorf("%s with CreditCharge %d returned %s, want %s", operation, charge, got, want)
					}
					return reply
				}
				read := commands.NewReadRequest()
				read.FileId, read.Length = id, singleCredit+1
				write := commands.NewWriteRequest()
				write.FileId, write.Data = id, replacement
				if operation == "READ" {
					want := initial
					if handle.share == "IPC$" {
						if n, err := c.WriteFile(id, 0, []byte{1}); n != 1 || err != nil {
							t.Fatalf("prime pipe with one byte: %d, %v", n, err)
						}
						want = initial[:singleCredit]
					}
					send(read, 0, nt_status.NT_STATUS_INVALID_PARAMETER)
					send(read, 1, nt_status.NT_STATUS_INVALID_PARAMETER)
					got := send(read, 2, nt_status.NT_STATUS_SUCCESS)
					var reply commands.ReadResponse
					if _, err := reply.Unmarshal(got.body); err != nil || !bytes.Equal(reply.Data, want) {
						t.Errorf("two-credit READ returned %d bytes, want the original %d bytes, error %v", len(reply.Data), len(want), err)
					}
					read.Length = singleCredit
					send(read, 0, nt_status.NT_STATUS_SUCCESS)
				} else {
					send(write, 0, nt_status.NT_STATUS_INVALID_PARAMETER)
					send(write, 1, nt_status.NT_STATUS_INVALID_PARAMETER)
					want := initial
					if handle.share == "IPC$" {
						want = nil
					}
					if data, err := c.ReadFile(id, 0, singleCredit+1); err != nil || !bytes.Equal(data, want) {
						t.Errorf("rejected WRITEs changed data: READ returned %d bytes, want %d, error %v", len(data), len(want), err)
					}
					send(write, 2, nt_status.NT_STATUS_SUCCESS)
				}
				if err := c.Echo(); err != nil {
					t.Fatalf("ECHO after I/O: %v", err)
				}
			})
		}
	}
}

type creditTestPipe struct{ answer []byte }

func (p creditTestPipe) Transact(_ []byte, limit int) ([]byte, bool, error) {
	return p.answer[:min(limit, len(p.answer))], false, nil
}

func (creditTestPipe) Close() error {
	return nil
}
