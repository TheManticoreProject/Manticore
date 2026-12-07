package server_test

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestQueryInfoTransactionAndCreditLimits(t *testing.T) {
	const creditSize = 1 << 16
	const transactLimit = 2 * creditSize
	modern := dialects.SMB2_DIALECT_3_1_1
	legacy := dialects.SMB2_DIALECT_2_0_2
	ok, invalid := nt_status.NT_STATUS_SUCCESS, nt_status.NT_STATUS_INVALID_PARAMETER
	cases := []struct {
		name          string
		dialect       dialects.Dialect
		input, output uint32
		charge        uint16
		want          nt_status.NT_STATUS
	}{
		{"oversized uint32 output", modern, 0, 1 << 31, 1, invalid},
		{"transaction limit with enough credits", modern, 0, transactLimit + 1, 3, invalid},
		{"exact transaction limit", modern, 0, transactLimit, 2, ok},
		{"output larger than one credit", modern, 0, creditSize + 1, 1, invalid},
		{"input larger than one credit", modern, creditSize + 1, 8, 1, invalid},
		{"payload beyond an implicit credit", modern, 0, creditSize + 1, 0, invalid},
		{"exact implicit credit", modern, 0, creditSize, 0, ok},
		{"charge the larger direction", modern, creditSize + 1, creditSize + 1, 2, ok},
		{"larger than the legacy transaction limit", legacy, 0, creditSize + 1, 0, invalid},
		{"exact legacy transaction limit", legacy, 0, creditSize, 0, ok},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, port := startServer(t, server.Config{RequireSigning: true, MaxReadSize: transactLimit, MaxWriteSize: transactLimit})
			c, err := dial(t, port, tc.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			wantLimit := uint32(transactLimit)
			if tc.dialect == legacy {
				wantLimit = creditSize
			}
			if got := c.Connection.Server.MaxTransactSize; got != wantLimit {
				t.Fatalf("negotiated MaxTransactSize = %d, want %d", got, wantLimit)
			}
			file := byteRangeOpen(t, c, "hello.txt", fileflags.FILE_READ_ATTRIBUTES)
			request := commands.NewQueryInfoRequest()
			request.FileId = file
			request.InfoType = commands.SMB2_0_INFO_FILE
			request.FileInfoClass = uint8(infoclass.FileInternalInformation)
			msg := c.NewRequest(request)
			// Reserve only the number of credits that this test puts on the
			// wire, independently of the payload sizes it advertises.
			msg.Header.CreditCharge = tc.charge
			c.Connection.MessageId += uint64(max(tc.charge, 1) - 1)
			request.OutputBufferLength = tc.output
			request.Input = make([]byte, tc.input)
			echo := c.NewRequest(commands.NewEchoRequest())
			answers, err := c.SendUnrelatedCompound([]*message.Message{msg, echo})
			if err != nil {
				t.Fatal(err)
			}
			if got := nt_status.NT_STATUS(answers[0].Header.Status); got != tc.want {
				t.Errorf("QUERY_INFO = %s, want %s", got, tc.want)
			}
			if tc.want.IsSuccess() && answers[0].Header.Status == 0 {
				answer, ok := answers[0].Command.(*commands.QueryInfoResponse)
				if !ok || len(answer.OutputBuffer) != 8 {
					t.Fatalf("expected an eight-byte FileInternalInformation response, got %+v", answers[0].Command)
				}
			}
			if got := nt_status.NT_STATUS(answers[1].Header.Status); got != nt_status.NT_STATUS_SUCCESS {
				t.Errorf("ECHO = %s, want success", got)
			}
		})
	}
}
