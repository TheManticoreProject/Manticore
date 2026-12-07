package server_test

import (
	"bytes"
	"strings"
	"testing"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestDiskSharePolicyRestrictsTreeAndFileAccess(t *testing.T) {
	fs := smb1.NewMemoryFileSystem("FILES")
	original := []byte("hello world")
	if err := fs.AddFile("hello.txt", original); err != nil {
		t.Fatal(err)
	}
	port := serveTestShare(t, server.Config{AllowGuest: true, AllowAnonymous: true}, &server.Share{
		Name: "files", FS: fs,
		AccessPolicy: func(identity server.ShareIdentity) server.ShareAccess {
			switch {
			case identity.IsAnonymous && identity.Domain == "" && identity.Username == "":
				return server.ShareAccess(255) // Invalid configuration fails closed.
			case identity.IsGuest && identity.Domain == "" && identity.Username == "":
				return server.ShareAccessReadOnly
			case !identity.IsGuest && !identity.IsAnonymous && identity.Domain == "LAB" && identity.Username == "alice":
				return server.ShareAccessReadWrite
			default:
				return server.ShareAccessDenied
			}
		},
	})
	guest := connectDiskPolicyTestSession(t, port, "UNVERIFIED", "unverified", "example")
	if err := guest.TreeConnect("files"); err != nil {
		t.Fatal(err)
	}
	guestTree := guest.Connection.TreeConnectTable[guest.Session.TreeId]
	if guestTree.MaximalAccess != 0x001200A9 {
		t.Fatalf("read-only tree mask = %#08x, want 0x001200a9", guestTree.MaximalAccess)
	}
	_, contexts := createMaxAccessFile(t, guest, commands.SMB2_OPLOCK_LEVEL_NONE,
		createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess})
	assertMaxAccess(t, contexts, nt_status.NT_STATUS_SUCCESS, guestTree.MaximalAccess)

	const maximumAllowed = 0x02000000
	const shareAccess = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	file, err := guest.CreateFile("hello.txt", maximumAllowed, shareAccess, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = guest.WriteFile(file, 0, []byte("changed"))
	requireDiskPolicyDenial(t, "WRITE", err)
	requireDiskPolicyDenial(t, "SET_INFO EndOfFile", guest.SetEndOfFile(file, 1))
	content, err := guest.ReadFile(file, 0, uint32(len(original)))
	if err != nil || !bytes.Equal(content, original) {
		t.Fatalf("read-only file content = %q, err=%v", content, err)
	}
	if err := guest.CloseFile(file); err != nil {
		t.Fatal(err)
	}
	_, err = guest.CreateFile("hello.txt", fileflags.GENERIC_WRITE, shareAccess, fileflags.FILE_OPEN, 0)
	requireDiskPolicyDenial(t, "explicit write access", err)
	_, err = guest.CreateFile("hello.txt", maximumAllowed, shareAccess, fileflags.FILE_OVERWRITE, 0)
	requireDiskPolicyDenial(t, "overwrite", err)
	_, err = guest.CreateFile("new.txt", maximumAllowed, shareAccess, fileflags.FILE_CREATE, 0)
	requireDiskPolicyDenial(t, "create", err)
	_, err = guest.CreateFile("hello.txt", maximumAllowed, shareAccess, fileflags.FILE_OPEN, fileflags.FILE_DELETE_ON_CLOSE)
	requireDiskPolicyDenial(t, "delete on close", err)

	member := connectDiskPolicyTestSession(t, port, "LAB", "alice", "Passw0rd!")
	if err := member.TreeConnect("files"); err != nil {
		t.Fatal(err)
	}
	memberTree := member.Connection.TreeConnectTable[member.Session.TreeId]
	if memberTree.MaximalAccess != 0x001F01FF {
		t.Fatalf("read-write tree mask = %#08x, want 0x001f01ff", memberTree.MaximalAccess)
	}
	if err := member.CreateDirectory("member-only"); err != nil {
		t.Fatalf("write granted by policy failed: %v", err)
	}

	anonymous := connectDiskPolicyTestSession(t, port, "", "", "")
	requireDiskPolicyDenial(t, "TREE_CONNECT with invalid policy value", anonymous.TreeConnect("files"))
}

func requireDiskPolicyDenial(t *testing.T, operation string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "STATUS_ACCESS_DENIED") {
		t.Fatalf("%s = %v, want STATUS_ACCESS_DENIED", operation, err)
	}
}
