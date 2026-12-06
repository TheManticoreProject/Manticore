package server

import (
	"errors"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

type directoryRetryTransport struct {
	transport.Transport
	failures chan struct{}
	sent     chan []byte
}

func (tr directoryRetryTransport) Send(frame []byte) (int, error) {
	if tr.failures != nil {
		close(tr.failures)
		return 0, errors.New("first connection closed")
	}
	tr.sent <- frame
	return len(frame), nil
}

func TestDirectoryLeaseBreakRetries(t *testing.T) {
	store := smb1.NewMemoryFileSystem("Files")
	table := newOplockTable()
	failed := make(chan struct{})
	written := make(chan []byte, 1)
	broken := &Connection{dialect: dialects.SMB2_DIALECT_3_1_1, clientGUID: [16]byte{1}, done: make(chan struct{}), transport: directoryRetryTransport{failures: failed}}
	live := &Connection{dialect: dialects.SMB2_DIALECT_3_1_1, clientGUID: broken.clientGUID, done: make(chan struct{}), transport: directoryRetryTransport{sent: written}}
	key := directoryLeaseFile{store: store, id: 1}
	contexts := []createcontext.CreateContext{createcontext.MarshalLeaseV2([16]byte{2}, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, 0)}
	old, newer := &response{}, &response{}
	for _, tc := range []struct {
		conn *Connection
		resp *response
	}{{broken, old}, {live, newer}} {
		opened := &Open{session: &Session{}, isDir: true, directoryLease: key}
		if level, _ := table.grant(tc.conn, opened, commands.SMB2_OPLOCK_LEVEL_LEASE, contexts, tc.resp, false); level != commands.SMB2_OPLOCK_LEVEL_LEASE {
			t.Fatalf("lease grant %x", level)
		}
	}
	old.onSent(nil)
	table.breakDirectory(key, smb1.DirectoryLeaseOwner{})
	select {
	case <-failed:
	case <-time.After(time.Second):
		t.Fatal("failed connection was not exercised")
	}
	newer.onSent(nil)
	select {
	case <-written:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("directory break was lost when first connection failed despite another granted open")
	}
}
