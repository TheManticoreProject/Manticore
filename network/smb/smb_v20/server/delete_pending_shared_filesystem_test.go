package server_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDeletePendingAcrossSharedFilesystemExports(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pathOnly    bool
		native      bool
		renameFirst bool
	}{
		{name: "stable file IDs"},
		{name: "path-keyed files", pathOnly: true},
		{name: "path-keyed file renamed through second export", pathOnly: true, renameFirst: true},
		{name: "native filesystem", native: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "target.txt"
			memory := replacementTestStore(t)
			var exported smb1.FileSystem = memory
			if tc.pathOnly {
				exported = lockPathFS{FileSystem: memory}
			}
			if tc.native {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, path), []byte("target.txt"), 0o600); err != nil {
					t.Fatal(err)
				}
				local, err := newLocalFS(t, root, "FILES")
				if err != nil {
					t.Fatal(err)
				}
				exported = local
			}
			a, b := deleteOnCloseTestConnections(t, exported, "alias")
			if err := b.TreeConnect("alias"); err != nil {
				t.Fatal(err)
			}
			owner := replacementTestOpen(t, a, path, fileflags.FILE_DELETE_ON_CLOSE)
			sibling := replacementTestOpen(t, b, path, 0)
			if tc.renameFirst {
				if err := b.RenameByHandle(sibling, "moved.txt", false); err != nil {
					t.Fatal(err)
				}
				path = "moved.txt"
			}
			if err := a.CloseFile(owner); err != nil {
				t.Fatal(err)
			}
			if _, err := exported.Stat(path); err != nil {
				t.Errorf("first CLOSE removed the shared entry: %v", err)
			}
			info, err := b.QueryFileStandardInfo(sibling)
			if err != nil || !info.DeletePending {
				t.Errorf("sibling FileStandardInformation = %+v, %v, want DeletePending", info, err)
			}
			rejectPendingCreate := func(name string, open func() error) {
				t.Helper()
				if err := open(); err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("CREATE through %s = %v, want STATUS_DELETE_PENDING", name, err)
				}
			}
			rejectPendingCreate("files", func() error {
				id, err := a.CreateFile(path, fileflags.FILE_READ_ATTRIBUTES, lockTestShare, fileflags.FILE_CREATE, 0)
				if err == nil {
					_ = a.CloseFile(id)
				}
				return err
			})
			rejectPendingCreate("alias", func() error {
				id, err := b.CreateFile(path, fileflags.FILE_READ_ATTRIBUTES, lockTestShare, fileflags.FILE_OPEN, 0)
				if err == nil {
					_ = b.CloseFile(id)
				}
				return err
			})
			if err := b.CloseFile(sibling); err != nil {
				t.Fatal(err)
			}
			recreated, err := a.CreateFile(path, fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA, lockTestShare, fileflags.FILE_CREATE, 0)
			if err != nil {
				t.Fatalf("recreate after last CLOSE: %v", err)
			}
			if n, err := a.WriteFile(recreated, 0, []byte("replacement")); n != 11 || err != nil {
				t.Fatalf("write replacement: %d bytes, %v", n, err)
			}
			view := replacementTestOpen(t, b, path, 0)
			if data, err := b.ReadFile(view, 0, 11); string(data) != "replacement" || err != nil {
				t.Fatalf("read replacement through alternate export: %q, %v", data, err)
			}
		})
	}
}

func TestSharedFilesystemLastCloseSerializesCreateThroughOtherExport(t *testing.T) {
	memory := replacementTestStore(t)
	fs := &pauseAfterTargetRemoval{
		FileSystem: lockPathFS{FileSystem: memory}, removed: make(chan struct{}), release: make(chan struct{}),
	}
	// Arm the removal barrier only after the nonfinal CLOSE.
	fs.calls.Store(1)
	a, b := deleteOnCloseTestConnections(t, fs, "alias")
	if err := b.TreeConnect("alias"); err != nil {
		t.Fatal(err)
	}
	owner := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	sibling := replacementTestOpen(t, b, "target.txt", 0)
	if err := a.CloseFile(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Stat("target.txt"); err != nil {
		t.Fatalf("the nonfinal close removed the shared entry: %v", err)
	}
	fs.calls.Store(0)
	waitForClosingDeletion(t, fs.removed, fs.release, func() error { return b.CloseFile(sibling) }, func() error {
		id, err := a.CreateFile("target.txt", fileflags.FILE_READ_DATA, lockTestShare, fileflags.FILE_CREATE, 0)
		if err != nil {
			return err
		}
		return a.CloseFile(id)
	})
	if _, err := memory.Stat("target.txt"); err != nil {
		t.Fatalf("the old close removed the replacement: %v", err)
	}
}

type uncomparableFilesystem struct {
	smb1.FileSystem
	marker []byte
}

func TestDeletePendingDoesNotCrossDistinctFilesystems(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		name := "comparable"
		if wrap {
			name = "uncomparable"
		}
		t.Run(name, func(t *testing.T) {
			var first, second smb1.FileSystem = replacementTestStore(t), replacementTestStore(t)
			if wrap {
				first = uncomparableFilesystem{FileSystem: first, marker: []byte{1}}
				second = uncomparableFilesystem{FileSystem: second, marker: []byte{1}}
			}
			config := server.Config{RequireSigning: true}
			withTestIdentity(&config)
			srv, err := server.NewServer(config)
			if err != nil {
				t.Fatal(err)
			}
			for _, share := range []*server.Share{{Name: "files", FS: first}, {Name: "other", FS: second}} {
				if err := srv.AddShare(share); err != nil {
					t.Fatal(err)
				}
			}
			listener, err := transport.ListenTCP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go srv.Serve(listener)
			t.Cleanup(func() { _ = srv.Close() })
			a, err := dial(t, listener.Addr().(*net.TCPAddr).Port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			owner := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
			_ = replacementTestOpen(t, a, "target.txt", 0)
			if err := a.CloseFile(owner); err != nil {
				t.Fatal(err)
			}
			if err := a.TreeConnect("other"); err != nil {
				t.Fatal(err)
			}
			view := replacementTestOpen(t, a, "target.txt", 0)
			if data, err := a.ReadFile(view, 0, 10); string(data) != "target.txt" || err != nil {
				t.Fatalf("read from separate storage: %q, %v", data, err)
			}
		})
	}
}
