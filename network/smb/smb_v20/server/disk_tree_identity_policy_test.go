package server_test

import (
	"net"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func connectDiskPolicyTestSession(t *testing.T, port int, domain, user, password string) *client.Client {
	t.Helper()
	host := net.IPv4(127, 0, 0, 1)
	session := client.NewClientUsingTCPTransport(host, port)
	t.Cleanup(func() { session.Disconnect() })
	if err := session.Connect(host, port); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials(domain, user, password, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestDiskSharesDenyKeylessSessionsByDefault(t *testing.T) {
	_, port := startServer(t, server.Config{AllowGuest: true, AllowAnonymous: true})
	for _, test := range []struct {
		name      string
		domain    string
		username  string
		password  string
		anonymous bool
	}{
		{name: "unknown user admitted as guest", domain: "LAB", username: "unknown", password: "example"},
		{name: "explicit null session", anonymous: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := connectDiskPolicyTestSession(t, port, test.domain, test.username, test.password)
			if client.Session.IsAnonymous != test.anonymous || client.Session.IsGuest == test.anonymous {
				t.Fatalf("unexpected session flags, anonymous=%v guest=%v", client.Session.IsAnonymous, client.Session.IsGuest)
			}
			if err := client.TreeConnect("IPC$"); err != nil {
				t.Fatalf("IPC$ tree connect: %v", err)
			}
			if err := client.TreeConnect("files"); err == nil || !strings.Contains(err.Error(), "STATUS_ACCESS_DENIED") {
				t.Fatalf("disk tree connect = %v, want STATUS_ACCESS_DENIED", err)
			}
		})
	}
}
