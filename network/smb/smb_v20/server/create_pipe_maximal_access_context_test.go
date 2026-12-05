package server_test

import (
	"encoding/binary"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestCreatePipeMaximalAccessContext(t *testing.T) {
	tests := []struct {
		name       string
		handler    smb1.PipeHandler
		changeTime []byte
		status     nt_status.NT_STATUS
		access     uint32
	}{
		{
			name:   "built-in RPC pipe",
			status: nt_status.NT_STATUS_SUCCESS,
			access: fileflags.FILE_READ_DATA | fileflags.FILE_WRITE_DATA | fileflags.SYNCHRONIZE,
		},
		{
			name:       "pipe change time matches",
			changeTime: binary.LittleEndian.AppendUint64(nil, 0),
			status:     nt_status.NT_STATUS_NONE_MAPPED,
		},
		{
			name:       "custom pipe reports access",
			handler:    maximalAccessTestHandler{session: restrictedMaximalAccessPipe{}},
			changeTime: binary.LittleEndian.AppendUint64(nil, 1),
			status:     nt_status.NT_STATUS_SUCCESS,
			access:     fileflags.FILE_READ_DATA,
		},
		{
			name:    "custom pipe without access metadata",
			handler: maximalAccessTestHandler{session: maximalAccessTestPipe{}},
			status:  nt_status.NT_STATUS_NOT_SUPPORTED,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, port := startServer(t, server.Config{RequireSigning: true, Pipes: test.handler})
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			if err := c.TreeConnect("IPC$"); err != nil {
				t.Fatal(err)
			}
			if contexts := createPipeWithContexts(t, c); len(contexts) != 0 {
				t.Fatalf("unsolicited IPC$ CREATE contexts: %#v", contexts)
			}
			contexts := createPipeWithContexts(t, c,
				createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess, Data: test.changeTime})
			assertMaxAccess(t, contexts, test.status, test.access)
		})
	}
}

func createPipeWithContexts(t *testing.T, c *client.Client, contexts ...createcontext.CreateContext) []createcontext.CreateContext {
	t.Helper()
	raw, err := createcontext.Marshal(contexts)
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name = "srvsvc"
	req.ImpersonationLevel = 2
	req.DesiredAccess = fileflags.FILE_READ_DATA
	req.ShareAccess = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE
	req.CreateDisposition = fileflags.FILE_OPEN
	req.CreateContexts = raw
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	answer, ok := replies[0].Command.(*commands.CreateResponse)
	if !ok {
		t.Fatalf("IPC$ CREATE response: %T, status %#x", replies[0].Command, replies[0].Header.Status)
	}
	if err := c.CloseFile(answer.FileId); err != nil {
		t.Fatal(err)
	}
	parsed, err := createcontext.Parse(answer.CreateContexts)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

type maximalAccessTestHandler struct {
	session smb1.PipeSession
}

func (h maximalAccessTestHandler) OpenPipe(string) (smb1.PipeSession, error) {
	return h.session, nil
}

type maximalAccessTestPipe struct{}

func (maximalAccessTestPipe) Transact([]byte, int) ([]byte, bool, error) {
	return nil, false, nil
}

func (maximalAccessTestPipe) Close() error {
	return nil
}

type restrictedMaximalAccessPipe struct{ maximalAccessTestPipe }

func (restrictedMaximalAccessPipe) MaximalAccess() uint32 {
	return fileflags.FILE_READ_DATA
}
