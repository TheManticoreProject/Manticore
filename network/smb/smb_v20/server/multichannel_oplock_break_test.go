package server

import (
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
)

func TestOplockBreakSurvivingSMB3Channel(t *testing.T) {
	old := &Connection{dialect: dialects.SMB2_DIALECT_3_1_1, done: make(chan struct{})}
	sent := make(chan []byte, 1)
	current := &Connection{dialect: old.dialect, done: make(chan struct{}), transport: directoryRetryTransport{sent: sent}}
	shared := &multichannelSession{channels: map[*Connection]struct{}{current: {}}}
	visible := make(chan struct{})
	close(visible)
	close(old.done)
	grant := &oplockGrant{
		conn: old, session: &Session{shared: shared}, visible: visible,
		fileID: types.SMB2_FILEID{Persistent: 11, Volatile: 22},
	}
	(oplockBreak{grants: []*oplockGrant{grant}}).send()
	select {
	case frame := <-sent:
		h := header.NewHeader()
		if _, err := h.Unmarshal(frame); err != nil || h.Command != codes.SMB2_OPLOCK_BREAK {
			t.Fatalf("alternate break header %+v, %v", h, err)
		}
		body := commands.NewOplockBreakRequest()
		if _, err := body.Unmarshal(frame[header.SMB2_HEADER_SIZE:]); err != nil || body.OplockLevel != commands.SMB2_OPLOCK_LEVEL_NONE || body.FileId != grant.fileID {
			t.Fatalf("alternate break body %+v, %v", body, err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("surviving channel did not receive the break for the closed primary")
	}
}
