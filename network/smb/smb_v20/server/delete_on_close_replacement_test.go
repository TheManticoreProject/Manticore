package server_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

type blockedTargetCloseFS struct {
	smb1.FileSystem
	target           string
	started, release chan struct{}
}

func (fs blockedTargetCloseFS) Open(path string, flags smb1.OpenFlags) (smb1.File, error) {
	file, err := fs.FileSystem.Open(path, flags)
	if err != nil || path != fs.target {
		return file, err
	}
	return blockedTargetCloseFile{File: file, started: fs.started, release: fs.release}, nil
}

type blockedTargetCloseFile struct {
	smb1.File
	started, release chan struct{}
}

func (file blockedTargetCloseFile) Close() error {
	close(file.started)
	<-file.release
	return file.File.Close()
}

type caseInsensitiveRenameStore struct{ smb1.FileSystem }

func (store caseInsensitiveRenameStore) Rename(from, to string, replace bool) error {
	return store.FileSystem.Rename(strings.ToLower(from), strings.ToLower(to), replace)
}

func TestDeleteOnClosePreservesReplacement(t *testing.T) {
	memory := replacementTestStore(t)
	fs := blockedTargetCloseFS{FileSystem: memory, target: "target.txt", started: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, fs)
	target := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	source := replacementTestOpen(t, b, "source.txt", 0)
	waitForClosingDeletion(t, fs.started, fs.release, func() error { return a.CloseFile(target) },
		func() error { return b.RenameByHandle(source, "target.txt", true) })
	assertReplacementData(t, memory)
}

func TestDeleteOnCloseChecksCaseAliasReplacementIdentity(t *testing.T) {
	memory := replacementTestStore(t)
	a, b := deleteOnCloseTestConnections(t, caseInsensitiveRenameStore{memory})
	target := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	source := replacementTestOpen(t, b, "source.txt", 0)
	if err := b.RenameByHandle(source, "TARGET.TXT", true); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseFile(target); err != nil {
		t.Fatal(err)
	}
	assertReplacementData(t, memory)
}

func replacementTestStore(t *testing.T) *smb1.MemoryFileSystem {
	t.Helper()
	memory := smb1.NewMemoryFileSystem("CLOSE")
	for _, name := range []string{"source.txt", "target.txt"} {
		if err := memory.AddFile(name, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	return memory
}

func replacementTestOpen(t *testing.T, c *client.Client, path string, options uint32) types.SMB2_FILEID {
	t.Helper()
	id, err := c.CreateFile(path, fileflags.DELETE|fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_OPEN, options)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertReplacementData(t *testing.T, store smb1.FileSystem) {
	t.Helper()
	replacement, err := store.Open("target.txt", smb1.OpenFlags{Read: true})
	if err != nil {
		t.Fatalf("old CLOSE lost replacement: %v", err)
	}
	defer replacement.Close()
	data := make([]byte, len("source.txt"))
	if _, err := replacement.ReadAt(data, 0); err != nil || string(data) != "source.txt" {
		t.Fatalf("replacement data = %q, %v", data, err)
	}
}

func deleteOnCloseTestConnections(t *testing.T, store smb1.FileSystem, aliases ...string) (*client.Client, *client.Client) {
	t.Helper()
	config := server.Config{RequireSigning: true}
	withTestIdentity(&config)
	srv, err := server.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append([]string{"files"}, aliases...) {
		if err := srv.AddShare(&server.Share{Name: name, FS: store}); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := transport.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	t.Cleanup(func() { srv.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func waitForClosingDeletion(t *testing.T, started, release chan struct{}, closeFile, next func() error) {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- closeFile() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("CLOSE did not reach the controlled backend")
	}
	completed := make(chan error, 1)
	go func() { completed <- next() }()
	var finishedEarly bool
	select {
	case err := <-completed:
		finishedEarly = true
		t.Errorf("the next operation overtook CLOSE: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("CLOSE: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CLOSE did not complete")
	}
	if !finishedEarly {
		select {
		case err := <-completed:
			if err != nil {
				t.Errorf("operation after CLOSE: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("operation did not complete after CLOSE")
		}
	}
}

type blockedDeleteFileSystem struct {
	smb1.FileSystem
	deleting, release chan struct{}
}

func (fs blockedDeleteFileSystem) Remove(path string) error {
	if path == "parent/child.txt" {
		close(fs.deleting)
		<-fs.release
	}
	return fs.FileSystem.Remove(path)
}

func TestDeleteOnCloseSerializesParentRename(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("CLOSE")
	if err := memory.Mkdir("parent"); err != nil {
		t.Fatal(err)
	}
	if err := memory.AddFile("parent/child.txt", []byte("old")); err != nil {
		t.Fatal(err)
	}
	fs := blockedDeleteFileSystem{FileSystem: memory, deleting: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, fs)
	child, err := a.CreateFile(`parent\child.txt`, fileflags.DELETE|fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_OPEN, fileflags.FILE_DELETE_ON_CLOSE)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := b.CreateFile("parent", fileflags.DELETE|fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_OPEN, fileflags.FILE_DIRECTORY_FILE)
	if err != nil {
		t.Fatal(err)
	}

	waitForClosingDeletion(t, fs.deleting, fs.release, func() error { return a.CloseFile(child) },
		func() error { return b.RenameByHandle(directory, "moved", false) })
	entries, err := memory.ReadDir("moved", "")
	if err != nil || len(entries) != 0 {
		t.Errorf("renamed directory still contains the closed file: %+v, %v", entries, err)
	}
}

type pauseTargetRemoval struct {
	smb1.FileSystem
	entered, release chan struct{}
	calls            atomic.Int32
}

func (fs *pauseTargetRemoval) Remove(path string) error {
	if path == "target.txt" && fs.calls.Add(1) == 1 {
		close(fs.entered)
		<-fs.release
	}
	return fs.FileSystem.Remove(path)
}

func TestDeleteOnCloseSerializesReplacementAcrossShares(t *testing.T) {
	memory := replacementTestStore(t)
	fs := &pauseTargetRemoval{FileSystem: memory, entered: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, fs, "alias")
	if err := b.TreeConnect("alias"); err != nil {
		t.Fatal(err)
	}
	target := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	source := replacementTestOpen(t, b, "source.txt", 0)
	waitForClosingDeletion(t, fs.entered, fs.release, func() error { return a.CloseFile(target) },
		func() error { return b.RenameByHandle(source, "target.txt", true) })
	assertReplacementData(t, memory)
}

func TestDeleteOnCloseSerializesSiblingCloseAndCreate(t *testing.T) {
	memory := replacementTestStore(t)
	fs := &pauseTargetRemoval{FileSystem: memory, entered: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, fs)
	target := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	sibling := replacementTestOpen(t, b, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	waitForClosingDeletion(t, fs.entered, fs.release, func() error { return a.CloseFile(target) }, func() error {
		if err := b.CloseFile(sibling); err != nil {
			return err
		}
		_, err := b.CreateFile("target.txt", fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_CREATE, 0)
		return err
	})
	if _, err := memory.Stat("target.txt"); err != nil {
		t.Fatalf("the old closes removed the new file: %v", err)
	}
}

func TestDeleteOnClosePreservesNewFileWithoutBackingID(t *testing.T) {
	memory := replacementTestStore(t)
	fs := &pauseAfterTargetRemoval{FileSystem: lockPathFS{FileSystem: memory}, removed: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, fs)
	first := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	sibling := replacementTestOpen(t, b, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	if err := b.Lock(sibling, 0, 1, true, true); err != nil {
		t.Fatal(err)
	}
	var replacement types.SMB2_FILEID
	waitForClosingDeletion(t, fs.removed, fs.release, func() error { return a.CloseFile(first) }, func() error {
		var err error
		replacement, err = b.CreateFile("target.txt", fileflags.GENERIC_READ, lockTestShare, fileflags.FILE_CREATE, 0)
		return err
	})
	if err := b.Lock(replacement, 0, 1, true, true); err != nil {
		t.Errorf("the older file's lock affected its replacement: %v", err)
	}
	if err := b.CloseFile(sibling); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Stat("target.txt"); err != nil {
		t.Fatalf("a sibling close removed a newer entry at the same path: %v", err)
	}
}

type pauseAfterTargetRemoval struct {
	smb1.FileSystem
	removed, release chan struct{}
	calls            atomic.Int32
}

func (fs *pauseAfterTargetRemoval) Remove(path string) error {
	err := fs.FileSystem.Remove(path)
	if path == "target.txt" && fs.calls.Add(1) == 1 {
		close(fs.removed)
		<-fs.release
	}
	return err
}

func TestDeleteOnCloseSerializesReplacementOfAliasedSymlink(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "data.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source.txt", "target.txt"} {
		if err := os.Symlink("data.txt", filepath.Join(parent, name)); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}
	if err := os.Symlink("parent", filepath.Join(root, "alias")); err != nil {
		t.Skipf("directory symlink creation unavailable: %v", err)
	}
	fs, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	store := blockedTargetCloseFS{FileSystem: fs, target: "parent/target.txt", started: make(chan struct{}), release: make(chan struct{})}
	a, b := deleteOnCloseTestConnections(t, store)
	target := replacementTestOpen(t, a, `parent\target.txt`, fileflags.FILE_DELETE_ON_CLOSE)
	source := replacementTestOpen(t, b, `parent\source.txt`, 0)
	waitForClosingDeletion(t, store.started, store.release, func() error { return a.CloseFile(target) },
		func() error { return b.RenameByHandle(source, `alias\target.txt`, true) })
	if link, err := os.Readlink(filepath.Join(parent, "target.txt")); err != nil || link != "data.txt" {
		t.Fatalf("replacement link = %q, %v", link, err)
	}
}
