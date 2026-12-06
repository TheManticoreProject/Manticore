package server

import (
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
)

func TestDirectoryBreakWaitsForAnyPendingGrant(t *testing.T) {
	sent := make(chan []byte, 2)
	blocked := &Connection{dialect: dialects.SMB2_DIALECT_3_1_1, done: make(chan struct{}), transport: directoryRetryTransport{sent: sent}}
	ready := &Connection{dialect: dialects.SMB2_DIALECT_3_1_1, done: make(chan struct{}), transport: directoryRetryTransport{sent: sent}}
	first := &oplockGrant{conn: blocked, session: &Session{}, lease: &readLease{}, visible: make(chan struct{}), v2: true}
	second := &oplockGrant{conn: ready, session: &Session{}, lease: first.lease, visible: make(chan struct{}), v2: true}
	finished := make(chan struct{})
	go func() { oplockBreak{grants: []*oplockGrant{first, second}, epoch: 2}.send(); close(finished) }()
	defer func() { close(blocked.done); <-finished }()
	time.Sleep(30 * time.Millisecond)
	close(second.visible)
	select {
	case <-sent:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("a client-visible lease receives no break while the other CREATE remains blocked")
	}
}
