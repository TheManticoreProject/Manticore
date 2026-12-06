package server_test

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
)

func TestSMB3NotifyInterimBeforeCrossChannelCleanup(t *testing.T) {
	config := server.Config{}
	withTestIdentity(&config)
	configureBindingTest(&config)
	srv, err := server.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	if err := srv.AddShare(&server.Share{Name: "files", FS: smb1.NewMemoryFileSystem("FILES")}); err != nil {
		t.Fatal(err)
	}
	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resumePrimary := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(resumePrimary)
	srv.RegisterHandler(server.HandlerFunc(func(_ *server.Server, _ *server.Connection, _ server.ResponseWriter, msg *message.Message) bool {
		if msg.Header.Command == codes.SMB2_ECHO && msg.Header.SessionId == 0 && msg.Header.Reserved == 7654 {
			close(reached)
			<-resume
		}
		return false
	}))
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	port := int(listener.Addr().(*net.TCPAddr).Port)
	dialect := dialects.SMB2_DIALECT_3_0_2
	primary, err := dial(t, port, dialect, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	alternate := openAlternateTestConnection(t, port, dialect, primary.ClientGuid)
	sid, tid, key := primary.Session.SessionId, primary.Session.TreeId, primary.Session.SigningKey
	auth, req := newBindingTestAuth(t, "alice")
	status, _, resp := alternateChannelExchange(t, alternate, 1, sid, 0, key, req, nil)
	if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
		t.Fatalf("challenge %s", status)
	}
	req.SecurityBuffer = bindingTestAuthenticate(t, auth, resp)
	status, _, _ = alternateChannelExchange(t, alternate, 2, sid, 0, key, req, nil)
	if status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("bind %s", status)
	}
	sessionKey := auth.GetSessionKey()
	channelKey := security.DeriveKeysWithFullSessionKey(sessionKey[:16], sessionKey, dialect, nil, alternate.Connection.Cipher).Signing
	root, err := primary.CreateFile("", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}
	watch := commands.NewChangeNotifyRequest()
	watch.FileId, watch.OutputBufferLength, watch.CompletionFilter = root, 4096, filesystem.FILE_NOTIFY_CHANGE_FILE_NAME
	pause := primary.NewRequest(commands.NewEchoRequest())
	pause.Header.SessionId, pause.Header.TreeId, pause.Header.Reserved = 0, 0, 7654
	notify := primary.NewRequest(watch)
	// Message IDs must be in wire order.
	notify.Header.MessageId, pause.Header.MessageId = pause.Header.MessageId, notify.Header.MessageId
	asyncLockSend(t, primary, notify, pause)
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("primary did not buffer pending replies")
	}
	closeReq := commands.NewCloseRequest()
	closeReq.FileId = root
	status, _, _ = alternateChannelExchange(t, alternate, 3, sid, tid, channelKey, closeReq, nil)
	if status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("alternate CLOSE: %s", status)
	}
	resumePrimary()
	first := asyncLockReadFrame(t, primary)[0].header
	if first.MessageId != notify.Header.MessageId || first.Status != uint32(nt_status.NT_STATUS_PENDING) {
		t.Fatalf("first reply to CHANGE_NOTIFY = %s, wanted STATUS_PENDING", nt_status.NT_STATUS(first.Status))
	}
	second := asyncLockReadFrame(t, primary)[0].header
	if second.MessageId != first.MessageId || second.AsyncId != first.AsyncId || second.Status != uint32(nt_status.NT_STATUS_NOTIFY_CLEANUP) {
		t.Fatalf("final reply to CHANGE_NOTIFY = %s, wanted STATUS_NOTIFY_CLEANUP", nt_status.NT_STATUS(second.Status))
	}
}
