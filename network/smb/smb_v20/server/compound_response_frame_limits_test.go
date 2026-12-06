package server_test

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestCompoundResponseFitsTransportFrames(t *testing.T) {
	const directRead = 8 << 20
	const nbtRead = 1 << 16
	const nbtMaxFrame = 0x1ffff
	const responseOverhead = 64 + 16 // SMB2 header and READ response before its data.
	const nbtBoundary = nbtMaxFrame - 2*responseOverhead - nbtRead
	for _, tc := range []struct {
		name                 string
		nbt, encrypt, relate bool
		lengths              []int
		groups               []int
	}{
		{"Direct TCP signed", false, false, true, []int{directRead, directRead, 0}, []int{1, 2}},
		{"Direct TCP encrypted", false, true, false, []int{directRead, directRead}, []int{1, 1}},
		{"NetBIOS exact boundary", true, false, false, []int{nbtRead, nbtBoundary}, []int{2}},
		{"NetBIOS boundary exceeded by padding", true, false, false, []int{nbtRead - 1, nbtBoundary + 1}, []int{1, 1}},
		{"NetBIOS boundary exceeded by encryption", true, true, false, []int{nbtRead, nbtBoundary - 1}, []int{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maxRead := tc.lengths[0]
			data := bytes.Repeat([]byte{0x5a}, maxRead)
			store := smb1.NewMemoryFileSystem("FILES")
			if err := store.AddFile("payload.bin", data); err != nil {
				t.Fatal(err)
			}
			c := dialCompoundFrameFixture(t, store, tc.nbt, tc.encrypt, uint32(maxRead))
			id := byteRangeOpen(t, c, "payload.bin", fileflags.FILE_READ_DATA)
			grant := c.NewRequest(commands.NewEchoRequest())
			grant.Header.Credit = 512
			if _, err := c.SendUnrelatedCompound([]*message.Message{grant, c.NewRequest(commands.NewEchoRequest())}); err != nil {
				t.Fatal(err)
			}

			var requests []*message.Message
			for _, size := range tc.lengths {
				if size == 0 {
					requests = append(requests, c.NewRequest(commands.NewEchoRequest()))
					continue
				}
				read := commands.NewReadRequest()
				read.FileId, read.Length = id, uint32(size)
				requests = append(requests, c.NewRequest(read))
			}
			if tc.relate {
				for _, next := range requests[1:] {
					next.Header.SetFlags(flags.SMB2_FLAGS_RELATED_OPERATIONS)
					next.Header.SessionId, next.Header.TreeId = ^uint64(0), ^uint32(0)
					if read, ok := next.Command.(*commands.ReadRequest); ok {
						read.FileId = types.SMB2_FILEID{Persistent: ^uint64(0), Volatile: ^uint64(0)}
					}
				}
			}
			if tc.encrypt {
				wire, err := message.MarshalCompound(requests)
				if err != nil {
					t.Fatal(err)
				}
				wire, err = security.Encrypt(c.Connection.Cipher, c.Session.EncryptionKey, c.Session.SessionId, 1<<62, wire)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := c.Transport.Send(wire); err != nil {
					t.Fatal(err)
				}
			} else {
				asyncLockSend(t, c, requests...)
			}

			next := 0
			for _, group := range tc.groups {
				replies := asyncLockReadFrame(t, c)
				if len(replies) != group {
					t.Fatalf("frame starting at response %d has %d replies, want %d", next, len(replies), group)
				}
				for i, reply := range replies {
					request := requests[next]
					h := reply.header
					if h.Status != 0 || h.Command != request.Header.Command || h.MessageId != request.Header.MessageId ||
						h.SessionId != c.Session.SessionId || h.Credit == 0 || h.Flags.IsSigned() == tc.encrypt {
						t.Fatalf("unexpected response %d header %+v", next, h)
					}
					if i == 0 && h.Flags.IsRelatedOperations() {
						t.Fatalf("the first response in a transport frame has RELATED_OPERATIONS set")
					}
					if (i == group-1) != (h.NextCommand == 0) {
						t.Fatalf("bad NextCommand %d in response %d", h.NextCommand, next)
					}
					if h.Command == codes.SMB2_READ {
						var read commands.ReadResponse
						if _, err := read.Unmarshal(reply.body); err != nil || !bytes.Equal(read.Data, data[:tc.lengths[next]]) {
							t.Fatalf("response %d READ length = %d, want %d, error %v", next, len(read.Data), tc.lengths[next], err)
						}
					}
					next++
				}
			}
			if err := c.Echo(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func dialCompoundFrameFixture(t *testing.T, store smb1.FileSystem, netbios, encrypt bool, maxRead uint32) *client.Client {
	t.Helper()
	config := server.Config{RequireSigning: true, RequireEncryption: encrypt, MaxReadSize: maxRead, MaxWriteSize: maxRead}
	if !netbios {
		port := serveTestShare(t, config, &server.Share{Name: "files", FS: store})
		c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
		if err != nil {
			t.Fatal(err)
		}
		c.Transport.SetTimeout(10 * time.Second)
		return c
	}
	withTestIdentity(&config)
	srv, err := server.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.AddShare(&server.Share{Name: "files", FS: store}); err != nil {
		t.Fatal(err)
	}
	listener, err := transport.ListenNBT("127.0.0.1:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	t.Cleanup(func() { srv.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	ip := net.IPv4(127, 0, 0, 1)
	c := client.NewClientUsingNBTTransport(ip, port)
	c.Transport.SetTimeout(10 * time.Second)
	c.Profile = c.Profile.Clone()
	c.Profile.Dialects = []dialects.Dialect{dialects.SMB2_DIALECT_3_0_2}
	if err := c.Connect(ip, port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Disconnect() })
	creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	if err := c.TreeConnect("files"); err != nil {
		t.Fatal(err)
	}
	return c
}
