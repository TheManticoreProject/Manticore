package server_test

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
)

func TestIPCShareDisablesOfflineCaching(t *testing.T) {
	for _, test := range []struct {
		name      string
		encrypted bool
		diskFlags uint32
	}{
		{name: "signed"},
		{name: "encrypted", encrypted: true, diskFlags: commands.SMB2_SHAREFLAG_ENCRYPT_DATA},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, port := startServer(t, server.Config{RequireSigning: true, RequireEncryption: test.encrypted})
			client, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			disk := client.Connection.TreeConnectTable[client.Session.TreeId]
			if disk.ShareFlags != test.diskFlags {
				t.Errorf("disk ShareFlags = %#08x, want %#08x", disk.ShareFlags, test.diskFlags)
			}

			if err := client.TreeConnect("iPc$"); err != nil {
				t.Fatal(err)
			}
			pipe := client.Connection.TreeConnectTable[client.Session.TreeId]
			if pipe.ShareType != commands.SMB2_SHARE_TYPE_PIPE {
				t.Errorf("IPC$ ShareType = %#02x, want pipe", pipe.ShareType)
			}
			want := test.diskFlags | commands.SMB2_SHAREFLAG_NO_CACHING
			if pipe.ShareFlags != want {
				t.Errorf("IPC$ ShareFlags = %#08x, want %#08x", pipe.ShareFlags, want)
			}
		})
	}
}
