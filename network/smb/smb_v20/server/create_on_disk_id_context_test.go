package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestCreateOnDiskIDContext(t *testing.T) {
	t.Run("memory share", func(t *testing.T) {
		fs, port := startServer(t, server.Config{RequireSigning: true})
		info, err := fs.VolumeInfo()
		if err != nil {
			t.Fatal(err)
		}
		c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
		if err != nil {
			t.Fatal(err)
		}
		volumeID := checkCreateOnDiskID(t, c)
		if volumeID != uint64(info.SerialNumber) {
			t.Errorf("QFid volume ID %#x does not match the backend serial %#x", volumeID, info.SerialNumber)
		}
	})
	t.Run("local share", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
		fs, err := newLocalFS(t, root, "FILES")
		if err != nil {
			t.Fatal(err)
		}
		checkCreateOnDiskID(t, startMaximalAccessShare(t, fs, false))
	})
}

func checkCreateOnDiskID(t *testing.T, c *client.Client) uint64 {
	t.Helper()
	qfid := createcontext.CreateContext{Name: createcontext.NameQueryOnDiskID}
	maximum := createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess}
	lease := createcontext.MarshalLeaseV2([16]byte{1}, createcontext.SMB2_LEASE_READ_CACHING, [16]byte{}, 0)
	open, contexts := createOnDiskIDFile(t, c, "hello.txt", commands.SMB2_OPLOCK_LEVEL_LEASE, qfid, maximum, lease)
	fileID, volumeID := diskIdentity(t, contexts)
	if volumeID == 0 || fileID != storageFileIndex(t, c, open) || fileID == 0 || fileID == ^uint64(0) {
		t.Errorf("QFid returned file %#x and volume %#x, want the backend's identifiers", fileID, volumeID)
	}
	names := make(map[string]bool)
	for _, context := range contexts {
		names[string(context.Name)] = true
	}
	if len(contexts) != 3 || !names["MxAc"] || !names["RqLs"] {
		t.Errorf("CREATE did not retain its other contexts: %v", names)
	}
	if err := c.RenameByHandle(open, "moved.txt", false); err != nil {
		t.Fatal(err)
	}
	reopened, contexts := createOnDiskIDFile(t, c, "moved.txt", commands.SMB2_OPLOCK_LEVEL_NONE, qfid)
	movedID, movedVolume := diskIdentity(t, contexts)
	if movedID != fileID || movedVolume != volumeID || movedID != storageFileIndex(t, c, reopened) {
		t.Errorf("QFid after rename returned file %#x and volume %#x, want %#x/%#x", movedID, movedVolume, fileID, volumeID)
	}
	return volumeID
}

func TestCreateOnDiskIDIgnoredForReconnectOrNonemptyData(t *testing.T) {
	_, port := startServer(t, server.Config{})
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	reconnects := []createcontext.CreateContext{
		createcontext.MarshalDurableHandleReconnectV1(1, 2),
		createcontext.MarshalDurableHandleReconnectV2(1, 2, [16]byte{3}, 0),
	}
	for _, reconnect := range reconnects {
		t.Run(string(reconnect.Name), func(t *testing.T) {
			_, contexts := createOnDiskIDFile(t, c, "hello.txt", commands.SMB2_OPLOCK_LEVEL_NONE,
				createcontext.CreateContext{Name: createcontext.NameQueryOnDiskID}, reconnect)
			for _, context := range contexts {
				if string(context.Name) == "QFid" {
					t.Fatal("durable reconnect request received an on-disk ID")
				}
			}
		})
	}
	t.Run("nonempty query data", func(t *testing.T) {
		_, contexts := createOnDiskIDFile(t, c, "hello.txt", commands.SMB2_OPLOCK_LEVEL_NONE,
			createcontext.CreateContext{Name: createcontext.NameQueryOnDiskID, Data: []byte{1}})
		if len(contexts) != 0 {
			t.Errorf("a nonempty QFid request returned contexts %#v", contexts)
		}
	})
}

func createOnDiskIDFile(t *testing.T, c *client.Client, path string, oplock uint8, contexts ...createcontext.CreateContext) (types.SMB2_FILEID, []createcontext.CreateContext) {
	t.Helper()
	raw, err := createcontext.Marshal(contexts)
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewCreateRequest()
	req.Name = path
	req.ImpersonationLevel = 2
	req.DesiredAccess = fileflags.FILE_READ_ATTRIBUTES | fileflags.DELETE
	req.ShareAccess = fileflags.FILE_SHARE_READ | fileflags.FILE_SHARE_WRITE | fileflags.FILE_SHARE_DELETE
	req.CreateDisposition = fileflags.FILE_OPEN
	req.RequestedOplockLevel = oplock
	req.CreateContexts = raw
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := replies[0].Command.(*commands.CreateResponse)
	if !ok {
		t.Fatalf("CREATE response: %T, status %#x", replies[0].Command, replies[0].Header.Status)
	}
	t.Cleanup(func() { c.CloseFile(reply.FileId) })
	parsed, err := createcontext.Parse(reply.CreateContexts)
	if err != nil {
		t.Fatal(err)
	}
	return reply.FileId, parsed
}

func diskIdentity(t *testing.T, contexts []createcontext.CreateContext) (uint64, uint64) {
	t.Helper()
	for _, context := range contexts {
		if string(context.Name) != "QFid" {
			continue
		}
		if len(context.Data) != 32 || !bytes.Equal(context.Data[16:], make([]byte, 16)) {
			t.Fatalf("invalid QFid response %x", context.Data)
		}
		return binary.LittleEndian.Uint64(context.Data), binary.LittleEndian.Uint64(context.Data[8:])
	}
	t.Fatal("QFid response missing")
	return 0, 0
}
