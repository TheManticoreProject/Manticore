package server_test

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestSMB3ChannelBudgetAcrossSessions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		maxOpens int
	}{
		{name: "opens", maxOpens: 1},
		{name: "locks", maxOpens: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const dialect = dialects.SMB2_DIALECT_3_1_1
			const insufficient = nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
			config := server.Config{MaxOpensPerConnection: tc.maxOpens, MaxLocksPerConnection: 1}
			configureBindingTest(&config)
			_, port := startServer(t, config)
			first, err := dial(t, port, dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			alternate := openAlternateTestConnection(t, port, dialect, first.ClientGuid)
			second := openAlternateTestConnection(t, port, dialect, first.ClientGuid)
			creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
			if err != nil {
				t.Fatal(err)
			}
			startSession := func(c *client.Client) {
				t.Helper()
				if err := c.SessionSetup(creds); err != nil {
					t.Fatal(err)
				}
				if err := c.TreeConnect("files"); err != nil {
					t.Fatal(err)
				}
			}
			startSession(second)
			firstFile := byteRangeOpen(t, first, "hello.txt", fileflags.GENERIC_READ)
			if err := first.Lock(firstFile, 0, 1, false, true); err != nil {
				t.Fatal(err)
			}
			bind := func(c *client.Client, messageID uint64, want nt_status.NT_STATUS) {
				t.Helper()
				id, key := c.Session.SessionId, c.Session.SigningKey
				auth, req := newBindingTestAuth(t, "alice")
				status, _, reply := alternateChannelExchange(t, alternate, messageID, id, 0, key, req, nil)
				if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
					t.Fatalf("binding challenge = %s", status)
				}
				req.SecurityBuffer = bindingTestAuthenticate(t, auth, reply)
				if status, _, _ := alternateChannelExchange(t, alternate, messageID+1, id, 0, key, req, nil); status != want {
					t.Fatalf("binding result = %s, want %s", status, want)
				}
			}
			bind(first, 1, nt_status.NT_STATUS_SUCCESS)
			bind(second, 3, nt_status.NT_STATUS_SUCCESS)
			secondFile, err := second.CreateFile("hello.txt", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ|fileflags.FILE_SHARE_WRITE, fileflags.FILE_OPEN, 0)
			if tc.maxOpens == 1 {
				checkByteRangeStatus(t, "open on second primary exceeds shared alternate's budget", err, insufficient)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				checkByteRangeStatus(t, "lock on second primary exceeds shared alternate's budget", second.Lock(secondFile, 2, 1, false, true), insufficient)
			}
			if t.Failed() {
				return
			}
			if err := first.Logoff(); err != nil {
				t.Fatal(err)
			}
			if tc.maxOpens == 1 {
				secondFile = byteRangeOpen(t, second, "hello.txt", fileflags.GENERIC_READ)
			}
			if err := second.Lock(secondFile, 2, 1, false, true); err != nil {
				t.Fatalf("LOGOFF did not release the shared lock budget: %v", err)
			}
			startSession(first)
			firstFile = byteRangeOpen(t, first, "hello.txt", fileflags.GENERIC_READ)
			if err := first.Lock(firstFile, 0, 1, false, true); err != nil {
				t.Fatal(err)
			}
			bind(first, 5, insufficient)
			if err := second.CloseFile(secondFile); err != nil {
				t.Fatal(err)
			}
			bind(first, 7, nt_status.NT_STATUS_SUCCESS)
		})
	}
}
