package server

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
)

func TestTreeConnectReturnsRequestedExtendedRights(t *testing.T) {
	for _, policy := range []struct {
		name      string
		signing   SigningPolicy
		guest     bool
		wantGuest uint32
	}{
		{name: "guests disabled", signing: SigningDisabled},
		{name: "mandatory signing excludes guests", signing: SigningRequired, guest: true},
		{name: "guests enabled", signing: SigningDisabled, guest: true, wantGuest: 0x001f01ff},
	} {
		t.Run(policy.name, func(t *testing.T) {
			srv, addr := serverWithAccount(t, policy.signing, func(c *Config) { c.AllowGuest = policy.guest })
			for _, share := range []*Share{
				{Name: "FILES", Type: ShareTypeDisk, FS: NewMemoryFileSystem("FILES")},
				{Name: "READONLY", Type: ShareTypeDisk, FS: NewMemoryFileSystem("READONLY"), ReadOnly: true},
			} {
				if err := srv.AddShare(share); err != nil {
					t.Fatal(err)
				}
			}
			session := establishSession(t, addr, captureDomain, captureUsername, capturePassword, policy.signing == SigningRequired)

			for _, tc := range []struct {
				name      string
				share     string
				flags     types.USHORT
				wantWords uint8
				wantMax   uint32
				wantGuest uint32
			}{
				{"ordinary", "FILES", 0, 3, 0, 0},
				{"extended writable", "FILES", 0x0008, 7, 0x001f01ff, policy.wantGuest},
				{"extended read-only", "READONLY", 0x0008, 7, 0x001200a9, policy.wantGuest & 0x001200a9},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req := commands.NewTreeConnectAndxRequest()
					req.Flags = tc.flags
					req.Password = []types.UCHAR{0}
					req.PasswordLength = 1
					req.Path = append(utf16.EncodeUTF16LE(`\\host\`+tc.share), 0, 0)
					req.Service = []types.UCHAR("?????\x00")
					reply := sendOnSession(t, session, codes.SMB_COM_TREE_CONNECT_ANDX, req)
					if reply.Header.Status != 0 {
						t.Fatalf("tree connect status: %#08x", reply.Header.Status)
					}
					resp, ok := reply.Command.(*commands.TreeConnectAndxResponse)
					if !ok {
						t.Fatalf("tree connect response: %T", reply.Command)
					}
					if got := uint8(resp.GetParameters().WordCount); got != tc.wantWords {
						t.Errorf("wire WordCount = %d, want %d", got, tc.wantWords)
					}
					if got := uint32(resp.MaximalShareAccessRights); got != tc.wantMax {
						t.Errorf("maximal access = %#08x, want %#08x", got, tc.wantMax)
					}
					if got := uint32(resp.GuestMaximalShareAccessRights); got != tc.wantGuest {
						t.Errorf("guest maximal access = %#08x, want %#08x", got, tc.wantGuest)
					}
				})
			}
		})
	}
}
