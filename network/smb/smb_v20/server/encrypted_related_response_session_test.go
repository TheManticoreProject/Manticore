package server

import (
	"bytes"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestEncryptedRelatedRequestsKeepTransformSessionAfterCustomResponse(t *testing.T) {
	const readerID, writerID = 10, 11
	for _, cancel := range []bool{false, true} {
		s, err := NewServer(Config{RequireEncryption: true, RequireSigning: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddShare(&Share{Name: "files", FS: smb1.NewMemoryFileSystem("files"), AccessPolicy: func(identity ShareIdentity) ShareAccess {
			if identity.Username == "writer" {
				return ShareAccessReadWrite
			}
			return ShareAccessDenied
		}}); err != nil {
			t.Fatal(err)
		}
		s.RegisterHandler(HandlerFunc(func(_ *Server, _ *Connection, w ResponseWriter, r *message.Message) bool {
			if r.Header.Command != codes.SMB2_ECHO {
				return false
			}
			w.SetResponseSessionID(writerID)
			w.WriteResponse(commands.NewEchoResponse())
			return true
		}))
		c := newConnection(s, discardTransport{}, nil)
		c.dialect = dialects.SMB2_DIALECT_3_1_1
		c.cipher = commands.SMB2_ENCRYPTION_AES128_GCM
		key := bytes.Repeat([]byte{0x11}, 16)
		c.sessions[readerID] = &Session{id: readerID, Username: "reader", established: true, encryptData: true, decryptionKey: key, encryptionKey: key}
		c.sessions[writerID] = &Session{id: writerID, Username: "writer", established: true, encryptData: true, trees: make(map[uint32]*Tree)}
		first := message.NewMessage()
		first.Header.SessionId = readerID
		first.Header.Credit = 2
		first.SetCommand(commands.NewEchoRequest())
		second := encryptedTreeConnectRequest(writerID)
		second.Header.AddFlags(flags.SMB2_FLAGS_RELATED_OPERATIONS)
		second.Header.MessageId = 1
		var cancelled uint64
		if cancel {
			second.SetCommand(commands.NewCancelRequest())
			for _, id := range []uint64{readerID, writerID} {
				c.notifies[id] = &pendingNotify{messageID: 1, session: c.sessions[id], stopped: make(chan struct{}), reply: func(status nt_status.NT_STATUS, _ command_interface.CommandInterface) {
					if status == nt_status.NT_STATUS_CANCELLED {
						cancelled = id
					}
				}}
			}
		}
		wire, err := message.MarshalCompound([]*message.Message{first, second})
		if err != nil {
			t.Fatal(err)
		}
		frame, err := security.Encrypt(c.cipher, key, readerID, 1, wire)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.handleFrame(frame); err != nil {
			t.Fatal(err)
		}
		if cancel {
			if cancelled != readerID {
				t.Fatalf("related cancel finished notification for session %d, want %d", cancelled, readerID)
			}
		} else if c.nextTreeID != 0 {
			t.Errorf("related TREE_CONNECT allocated %d tree(s) outside the transform identity", c.nextTreeID)
		}
	}
}
