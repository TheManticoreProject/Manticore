package server_test

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

func TestDeletePendingAcrossEqualAndNestedNativeRoots(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("requires native share-root names")
	}
	for _, tc := range []struct {
		name       string
		nested     bool
		innerOwner bool
		rename     bool
		moveRoot   bool
	}{
		{name: "equal roots"},
		{name: "nested roots", nested: true},
		{name: "inner share owns deletion", nested: true, innerOwner: true},
		{name: "rename through wider root", nested: true, innerOwner: true, rename: true},
		{name: "rename the nested root itself", nested: true, innerOwner: true, moveRoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.moveRoot && runtime.GOOS != "linux" {
				t.Skip("requires renaming a Linux directory with open children")
			}
			root := t.TempDir()
			outerPath, innerPath := "target.txt", "target.txt"
			innerRoot := root
			if tc.nested {
				innerRoot = filepath.Join(root, "inner")
				if err := os.Mkdir(innerRoot, 0o700); err != nil {
					t.Fatal(err)
				}
				outerPath = "inner/target.txt"
			}
			if err := os.WriteFile(filepath.Join(innerRoot, innerPath), []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			outerFS, err := newLocalFS(t, root, "OUTER")
			if err != nil {
				t.Fatal(err)
			}
			innerFS, err := newLocalFS(t, innerRoot, "INNER")
			if err != nil {
				t.Fatal(err)
			}
			outer, inner := nativeDeletePendingConnections(t, outerFS, innerFS)
			owner, sibling := outer, inner
			ownerPath, siblingPath := outerPath, innerPath
			if tc.innerOwner {
				owner, sibling = inner, outer
				ownerPath, siblingPath = innerPath, outerPath
			}
			keep := replacementTestOpen(t, owner, ownerPath, fileflags.FILE_DELETE_ON_CLOSE)
			view := replacementTestOpen(t, sibling, siblingPath, 0)
			if tc.rename {
				if err := sibling.RenameByHandle(view, "inner/moved.txt", false); err != nil {
					t.Fatalf("rename through wider root: %v", err)
				}
				info, err := owner.QueryFileAllInfo(keep)
				if err != nil || info.FileName != `\moved.txt` {
					t.Errorf("inner share FileAllInformation = %+v, %v, want moved.txt", info, err)
				}
				ownerPath, siblingPath = "moved.txt", "inner/moved.txt"
				innerPath = ownerPath
			}
			if tc.moveRoot {
				directory := replacementTestOpen(t, outer, "inner", fileflags.FILE_DIRECTORY_FILE)
				if err := outer.RenameByHandle(directory, "relocated", false); err != nil {
					t.Fatalf("move the nested share root: %v", err)
				}
				if err := outer.CloseFile(directory); err != nil {
					t.Fatal(err)
				}
				innerRoot = filepath.Join(root, "relocated")
				siblingPath = "relocated/target.txt"
			}
			if err := owner.CloseFile(keep); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(innerRoot, innerPath)); err != nil {
				t.Errorf("first CLOSE removed shared native link: %v", err)
			}
			info, err := sibling.QueryFileStandardInfo(view)
			if err != nil || !info.DeletePending {
				t.Errorf("sibling FileStandardInformation = %+v, %v, want DeletePending", info, err)
			}
			for _, target := range []struct {
				client *client.Client
				path   string
			}{{owner, ownerPath}, {sibling, siblingPath}} {
				fresh, err := target.client.CreateFile(target.path, fileflags.FILE_READ_ATTRIBUTES, lockTestShare, fileflags.FILE_OPEN, 0)
				if err == nil {
					_ = target.client.CloseFile(fresh)
				}
				if err == nil || !strings.Contains(err.Error(), "0xc0000056") {
					t.Errorf("open %q while sibling is active: %v, want STATUS_DELETE_PENDING", target.path, err)
				}
			}
			if err := sibling.CloseFile(view); err != nil {
				t.Fatal(err)
			}
			fresh, err := owner.CreateFile(ownerPath, fileflags.FILE_READ_DATA|fileflags.FILE_WRITE_DATA, lockTestShare, fileflags.FILE_CREATE, 0)
			if err != nil {
				t.Fatalf("recreate after last CLOSE: %v", err)
			}
			if n, err := owner.WriteFile(fresh, 0, []byte("replacement")); n != 11 || err != nil {
				t.Fatalf("write replacement: %d bytes, %v", n, err)
			}
			verify := replacementTestOpen(t, sibling, siblingPath, 0)
			if data, err := sibling.ReadFile(verify, 0, 11); string(data) != "replacement" || err != nil {
				t.Fatalf("read recreated entry through other root: %q, %v", data, err)
			}
		})
	}
}

func TestNativeDeletePendingKeepsOriginalShareBoundaryAfterRename(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("requires native share-root names")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "inner")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "target.txt"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	wide, err := newLocalFS(t, root, "WIDE")
	if err != nil {
		t.Fatal(err)
	}
	narrow, err := newLocalFS(t, sub, "NARROW")
	if err != nil {
		t.Fatal(err)
	}
	outer, inner := nativeDeletePendingConnections(t, wide, narrow)
	owner, err := inner.CreateFile("target.txt", fileflags.DELETE|fileflags.GENERIC_READ|fileflags.FILE_WRITE_ATTRIBUTES,
		fileflags.FILE_SHARE_READ|fileflags.FILE_SHARE_DELETE, fileflags.FILE_OPEN, fileflags.FILE_DELETE_ON_CLOSE)
	if err != nil {
		t.Fatal(err)
	}
	sibling := replacementTestOpen(t, outer, "inner/target.txt", 0)
	if err := outer.RenameByHandle(sibling, "moved.txt", false); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(sub, "target.txt")
	if err := os.WriteFile(replacement, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, err := inner.CreateFile("target.txt", fileflags.GENERIC_WRITE, lockTestShare, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Errorf("open replacement for writing with old handle still open: %v", err)
	} else if err := inner.CloseFile(writer); err != nil {
		t.Fatal(err)
	}
	basic := filesystem.FileBasicInformation{FileAttributes: fileflags.FILE_ATTRIBUTE_READONLY}
	data, err := basic.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := inner.SetInfo(owner, commands.SMB2_0_INFO_FILE, uint8(infoclass.FileBasicInformation), 0, data); err == nil || !strings.Contains(err.Error(), "0xc0000022") {
		t.Errorf("SET_INFO on moved entry: %v, want STATUS_ACCESS_DENIED", err)
	}
	if err := inner.SetDeleteOnClose(owner, true); err == nil || !strings.Contains(err.Error(), "0xc0000022") {
		t.Errorf("mark moved entry delete-on-close: %v, want STATUS_ACCESS_DENIED", err)
	}
	if entry, err := narrow.Stat("target.txt"); err != nil || entry.ReadOnly {
		t.Errorf("replacement attributes after SET_INFO = %+v, %v, want writable", entry, err)
	}
	if err := inner.RenameByHandle(owner, "wrong.txt", false); err == nil || !strings.Contains(err.Error(), "0xc0000022") {
		t.Errorf("rename of an entry outside the original share: %v, want STATUS_ACCESS_DENIED", err)
	}
	if err := inner.CloseFile(owner); err != nil {
		t.Fatal(err)
	}
	if err := outer.CloseFile(sibling); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{filepath.Join(root, "moved.txt"): "original", replacement: "replacement"} {
		if got, err := os.ReadFile(path); string(got) != want || err != nil {
			t.Errorf("%s = %q, %v, want %q", path, got, err, want)
		}
	}
}

func TestNativeHandleOutsideShareCannotAddressReplacementDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires renaming a Linux directory with open handles")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "inner")
	replacement := filepath.Join(sub, "directory")
	if err := os.MkdirAll(replacement, 0o700); err != nil {
		t.Fatal(err)
	}
	wide, err := newLocalFS(t, root, "WIDE")
	if err != nil {
		t.Fatal(err)
	}
	narrow, err := newLocalFS(t, sub, "NARROW")
	if err != nil {
		t.Fatal(err)
	}
	changes := make(chan smb1.ChangeNotification, 1)
	watched := &nativeRootTestWatcher{LocalFileSystem: narrow, changes: changes}
	outer, inner := nativeDeletePendingConnections(t, wide, watched)
	owner := replacementTestOpen(t, inner, "directory", fileflags.FILE_DIRECTORY_FILE)
	notifyOwner := replacementTestOpen(t, inner, "directory", fileflags.FILE_DIRECTORY_FILE)
	send := func(command command_interface.CommandInterface) lockWireReply {
		t.Helper()
		wire := inner.NewRequest(command)
		asyncLockSend(t, inner, wire)
		replies := asyncLockReadFrame(t, inner)
		if len(replies) != 1 || replies[0].header.MessageId != wire.Header.MessageId {
			t.Fatalf("unexpected response to %s", wire.Header.Command)
		}
		return replies[0]
	}
	notify := commands.NewChangeNotifyRequest()
	notify.FileId, notify.OutputBufferLength = notifyOwner, 4096
	pending := send(notify)
	if got := nt_status.NT_STATUS(pending.header.Status); got != nt_status.NT_STATUS_PENDING {
		t.Fatalf("initial CHANGE_NOTIFY returned %s, want STATUS_PENDING", got)
	}
	sibling := replacementTestOpen(t, outer, "inner/directory", fileflags.FILE_DIRECTORY_FILE)
	if err := outer.RenameByHandle(sibling, "moved", false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(replacement, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replacement, "unrelated.txt"), []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inner.QueryFileStandardInfo(owner); err == nil || !strings.Contains(err.Error(), "0xc0000022") {
		t.Errorf("query moved directory: %v, want STATUS_ACCESS_DENIED", err)
	}
	list := commands.NewQueryDirectoryRequest()
	list.FileId = owner
	list.FileInformationClass = uint8(infoclass.FileNamesInformation)
	list.FileName, list.OutputBufferLength = "*", 4096
	if got := nt_status.NT_STATUS(send(list).header.Status); got != nt_status.NT_STATUS_ACCESS_DENIED {
		t.Errorf("QUERY_DIRECTORY returned %s, want STATUS_ACCESS_DENIED", got)
	}
	closeRequest := commands.NewCloseRequest()
	closeRequest.FileId, closeRequest.Flags = owner, commands.SMB2_CLOSE_FLAG_POSTQUERY_ATTRIB
	out := send(closeRequest)
	var closed commands.CloseResponse
	if _, err := closed.Unmarshal(out.body); err != nil || out.header.Status != 0 || closed.Flags != 0 {
		t.Errorf("CLOSE returned status %#x and attributes flag %#x, error %v", out.header.Status, closed.Flags, err)
	}
	if got := nt_status.NT_STATUS(send(notify).header.Status); got != nt_status.NT_STATUS_ACCESS_DENIED {
		t.Errorf("CHANGE_NOTIFY returned %s, want STATUS_ACCESS_DENIED", got)
	}
	// Deliver an event from the old polling path after it names the replacement.
	changes <- smb1.ChangeNotification{Name: "unrelated.txt", Action: uint32(filesystem.FileActionAdded)}
	replies := asyncLockReadFrame(t, inner)
	if len(replies) != 1 || replies[0].header.AsyncId != pending.header.AsyncId ||
		nt_status.NT_STATUS(replies[0].header.Status) != nt_status.NT_STATUS_NOTIFY_CLEANUP {
		t.Errorf("pending watch reported a change on the replacement: %+v", replies)
	}
}

type nativeRootTestWatcher struct {
	*smb1.LocalFileSystem
	changes <-chan smb1.ChangeNotification
}

func (w *nativeRootTestWatcher) Watch(path string, recursive bool) (<-chan smb1.ChangeNotification, func(), error) {
	if w.changes == nil {
		return w.LocalFileSystem.Watch(path, recursive)
	}
	changes := w.changes
	w.changes = nil
	return changes, func() {}, nil
}

func TestDeletePendingOnNativeRootsDoesNotMatchIndependentNames(t *testing.T) {
	one, two := t.TempDir(), t.TempDir()
	for _, root := range []string{one, two} {
		if err := os.WriteFile(filepath.Join(root, "target.txt"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := newLocalFS(t, one, "FIRST")
	if err != nil {
		t.Fatal(err)
	}
	second, err := newLocalFS(t, two, "SECOND")
	if err != nil {
		t.Fatal(err)
	}
	a, b := nativeDeletePendingConnections(t, first, second)
	owner := replacementTestOpen(t, a, "target.txt", fileflags.FILE_DELETE_ON_CLOSE)
	sibling := replacementTestOpen(t, a, "target.txt", 0)
	if err := a.CloseFile(owner); err != nil {
		t.Fatal(err)
	}
	independent := replacementTestOpen(t, b, "target.txt", 0)
	if got, err := b.ReadFile(independent, 0, 8); string(got) != "original" || err != nil {
		t.Fatalf("read from separate native root: %q, %v", got, err)
	}
	if err := a.CloseFile(sibling); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(two, "target.txt")); err != nil {
		t.Fatalf("closing first root removed an entry on its sibling root: %v", err)
	}
}

func nativeDeletePendingConnections(t *testing.T, outerFS, innerFS smb1.FileSystem) (*client.Client, *client.Client) {
	t.Helper()
	config := server.Config{RequireSigning: true}
	withTestIdentity(&config)
	srv, err := server.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, share := range []*server.Share{{Name: "files", FS: outerFS}, {Name: "inner", FS: innerFS}} {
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
	port := listener.Addr().(*net.TCPAddr).Port
	outer, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	inner, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	if err := inner.TreeConnect("inner"); err != nil {
		t.Fatal(err)
	}
	return outer, inner
}
