package server_test

import (
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestSMB3BindingRejectsDifferentDialect(t *testing.T) {
	config := server.Config{}
	configureBindingTest(&config)
	_, port := startServer(t, config)
	primary, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	alternate := openAlternateTestConnection(t, port, dialects.SMB2_DIALECT_3_0_2, primary.ClientGuid)
	_, req := newBindingTestAuth(t, "alice")
	status, _, _ := alternateChannelExchange(t, alternate, 1, primary.Session.SessionId, 0, primary.Session.SigningKey, req, nil)
	if status != nt_status.NT_STATUS_INVALID_PARAMETER {
		t.Fatalf("binding with a different negotiated profile = %s, wanted STATUS_INVALID_PARAMETER", status)
	}
}

func TestSMB3AltCloseCancelsPrimaryPendingLock(t *testing.T) {
	config := server.Config{}
	configureBindingTest(&config)
	_, port := startServer(t, config)
	dialect := dialects.SMB2_DIALECT_3_0_2
	primary, err := dial(t, port, dialect, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	primary.Transport.SetTimeout(2 * time.Second)
	owner, err := dial(t, port, dialect, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	alternate := openAlternateTestConnection(t, port, dialect, primary.ClientGuid)
	sid, tid, key := primary.Session.SessionId, primary.Session.TreeId, primary.Session.SigningKey
	auth, req := newBindingTestAuth(t, "alice")
	status, _, reply := alternateChannelExchange(t, alternate, 1, sid, 0, key, req, nil)
	if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
		t.Fatalf("challenge %s", status)
	}
	req.SecurityBuffer = bindingTestAuthenticate(t, auth, reply)
	status, _, _ = alternateChannelExchange(t, alternate, 2, sid, 0, key, req, nil)
	if status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("bind %s", status)
	}
	sessionKey := auth.GetSessionKey()
	channelKey := security.DeriveKeysWithFullSessionKey(sessionKey[:16], sessionKey, dialect, nil, alternate.Connection.Cipher).Signing

	held := byteRangeOpen(t, owner, "hello.txt", lockTestAccess)
	waiter := byteRangeOpen(t, primary, "hello.txt", lockTestAccess)
	if err := owner.Lock(held, 20, 2, true, true); err != nil {
		t.Fatal(err)
	}
	wait := asyncLockRequest(primary, waiter)
	asyncLockSend(t, primary, wait)
	interim := assertLockInterim(t, primary, wait)
	closeReq := commands.NewCloseRequest()
	closeReq.FileId = waiter
	status, _, _ = alternateChannelExchange(t, alternate, 3, sid, tid, channelKey, closeReq, nil)
	if status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("alternate CLOSE: %s", status)
	}
	// Unlock the range on its owner. A stale waiter would claim it and answer
	// SUCCESS, rather than producing the final cancellation owed after CLOSE.
	if err := owner.Unlock(held, 20, 2); err != nil {
		t.Fatal(err)
	}
	assertLockFinal(t, asyncLockReadFrame(t, primary)[0], interim, nt_status.NT_STATUS_RANGE_NOT_LOCKED)
}
