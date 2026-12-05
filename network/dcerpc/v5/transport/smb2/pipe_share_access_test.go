package smb2

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

type recordingPipeShareAccess struct {
	fakePipe
	shareAccess uint32
}

func (p *recordingPipeShareAccess) CreateFile(name string, desiredAccess, shareAccess, disposition, options uint32) (types.SMB2_FILEID, error) {
	p.shareAccess = shareAccess
	return p.fakePipe.CreateFile(name, desiredAccess, shareAccess, disposition, options)
}

func TestNamedPipeConnectUsesNoShareAccess(t *testing.T) {
	conn := &recordingPipeShareAccess{}
	pipe := newWithConn(conn, `\PIPE\srvsvc`)
	if err := pipe.Connect(); err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	if !conn.created {
		t.Fatal("named pipe CREATE was never sent")
	}
	if conn.shareAccess != fileflags.FILE_SHARE_NONE {
		t.Errorf("named pipe CREATE ShareAccess = %#x, want 0", conn.shareAccess)
	}
}
