package server

import (
	"testing"
	"time"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

func TestCloseOfReplacedPathPreservesReplacementByteRangeLocks(t *testing.T) {
	fs := smb1.NewMemoryFileSystem("FALLBACK")
	for _, path := range []string{"source", "target"} {
		if err := fs.AddFile(path, []byte(path)); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := NewServer(Config{})
	if err != nil {
		t.Fatal(err)
	}
	share := &Share{Name: "files", FS: fs}
	tree := &Tree{Share: share}
	a := &Connection{server: srv, opens: make(map[uint64]*Open)}
	b := &Connection{server: srv, opens: make(map[uint64]*Open)}
	addOpen := func(c *Connection, path string) *Open {
		t.Helper()
		file, err := fs.Open(path, smb1.OpenFlags{Read: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		open := &Open{id: 1, path: path, tree: tree, file: file}
		c.opens[open.id] = open
		srv.openFiles.add(open, path, path)
		srv.byteLocks.addOpen(open, smb1.FileAttr{})
		return open
	}
	source, target := addOpen(a, "source"), addOpen(b, "target")
	element := commands.LockElement{Offset: 0, Length: 1, Flags: commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK}
	if status := source.byteLocks.acquire(a, source, []commands.LockElement{element}); !status.IsSuccess() {
		t.Fatal(status)
	}

	closed := make(chan error, 1)
	func() {
		target.byteLocks.mutex.Lock()
		defer target.byteLocks.mutex.Unlock()
		go func() { closed <- b.closeOpen(target) }()
		// Pause CLOSE after the retiring open leaves the open registry but
		// before it retires the path-keyed lock state.
		deadline := time.Now().Add(2 * time.Second)
		for srv.openFiles.holdsAt(share, "target") {
			if time.Now().After(deadline) {
				t.Fatal("close did not remove the old target open")
			}
			time.Sleep(time.Millisecond)
		}
		share.pathMutex.Lock()
		defer share.pathMutex.Unlock()
		if err := fs.Rename("source", "target", true); err != nil {
			t.Fatal(err)
		}
		srv.renameOpens(share, "source", "target", "source", "target")
	}()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}

	replacement := addOpen(b, "target")
	replacement.byteLocks.mutex.RLock()
	defer replacement.byteLocks.mutex.RUnlock()
	if !conflictsWithByteRange(replacement.byteLocks.held, replacement, byteRange{offset: 0, length: 1}, false, false) {
		t.Fatal("close of the old target removed the replacement file's lock state")
	}
}
