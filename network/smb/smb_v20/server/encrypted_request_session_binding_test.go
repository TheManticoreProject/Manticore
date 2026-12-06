package server

import (
	"bytes"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
)

func TestEncryptedRequestUsesTransformSession(t *testing.T) {
	const readerID, writerID = 10, 11
	for _, test := range []struct {
		name         string
		firstSession uint64
		firstRelated bool
		second       string
		wantError    bool
	}{
		{name: "singleton session mismatch", firstSession: writerID, wantError: true},
		{name: "first request marked related", firstSession: readerID, firstRelated: true, wantError: true},
		{name: "unrelated tail session mismatch", firstSession: readerID, second: "mismatch", wantError: true},
		{name: "related tail inherits the session and tree", firstSession: readerID, second: "disconnect"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, err := NewServer(Config{RequireEncryption: true, RequireSigning: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AddShare(&Share{
				Name: "files", FS: smb1.NewMemoryFileSystem("files"),
				AccessPolicy: func(identity ShareIdentity) ShareAccess {
					if identity.Username == "writer" {
						return ShareAccessReadWrite
					}
					return ShareAccessReadOnly
				},
			}); err != nil {
				t.Fatal(err)
			}
			conn := newConnection(server, discardTransport{}, nil)
			conn.dialect = dialects.SMB2_DIALECT_3_1_1
			conn.cipher = commands.SMB2_ENCRYPTION_AES128_GCM
			readerKey := bytes.Repeat([]byte{0x11}, 16)
			writerKey := bytes.Repeat([]byte{0x22}, 16)
			conn.sessions[readerID] = &Session{
				id: readerID, Username: "reader", established: true, signingRequired: true, encryptData: true,
				decryptionKey: readerKey, encryptionKey: readerKey, trees: make(map[uint32]*Tree),
			}
			conn.sessions[writerID] = &Session{
				id: writerID, Username: "writer", established: true, signingRequired: true, encryptData: true,
				decryptionKey: writerKey, encryptionKey: writerKey, trees: make(map[uint32]*Tree),
			}

			first := encryptedTreeConnectRequest(test.firstSession)
			if test.firstRelated {
				first.Header.AddFlags(flags.SMB2_FLAGS_RELATED_OPERATIONS)
			}
			requests := []*message.Message{first}
			if test.second != "" {
				first.Header.Credit = 2

				second := encryptedTreeConnectRequest(writerID)
				second.Header.MessageId = 1
				if test.second == "disconnect" {
					second.SetCommand(commands.NewTreeDisconnectRequest())
					second.Header.AddFlags(flags.SMB2_FLAGS_RELATED_OPERATIONS)
					second.Header.SessionId = ^uint64(0)
					second.Header.TreeId = ^uint32(0)
				}
				requests = append(requests, second)
			}
			wire, err := message.MarshalCompound(requests)
			if err != nil {
				t.Fatal(err)
			}
			frame, err := security.Encrypt(conn.cipher, readerKey, readerID, 1, wire)
			if err != nil {
				t.Fatal(err)
			}
			err = conn.handleFrame(frame)
			if test.wantError {
				if err == nil || conn.nextTreeID != 0 {
					t.Fatalf("invalid frame: err=%v, trees allocated=%d", err, conn.nextTreeID)
				}
			} else if err != nil || conn.nextTreeID != 1 || len(conn.sessions[readerID].trees) != 0 {
				t.Fatalf("related connect/disconnect: err=%v, trees allocated=%d, attached=%d",
					err, conn.nextTreeID, len(conn.sessions[readerID].trees))
			}
		})
	}
}

func encryptedTreeConnectRequest(sessionID uint64) *message.Message {
	request := message.NewMessage()
	request.Header.SessionId = sessionID
	connect := commands.NewTreeConnectRequest()
	connect.Path = `\\fixture\files`
	request.SetCommand(connect)
	return request
}
