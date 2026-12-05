package client_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/signing"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestTreeConnectProtectsSessionKey(t *testing.T) {
	// Known answers use HMAC-MD5 with the padded or truncated 16-byte user
	// session key as the HMAC key and the MS-SMB SSKeyHash as its input.
	for _, test := range []struct {
		name      string
		userKey   string
		support   types.USHORT
		protected string
	}{
		{"normal key", "abcdefghijklmnop", 0x0020, "dbc2ffc61e3dfb0b53f62d592a01fe00"},
		{"short key", "abcdefgh", 0x0020, "4d3af6eb07a328cf568504f279b40c4f"},
		{"long key", "0123456789abcdef0123456789abcdef", 0x0020, "512e2c553757942d165da9b545cdf816"},
		{"no server support", "abcdefghijklmnop", 0x0001, ""},
		{"no user key", "", 0x0020, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := []byte(test.userKey)
			if test.protected != "" {
				var err error
				want, err = hex.DecodeString(test.protected)
				if err != nil {
					t.Fatal(err)
				}
			}

			transport := &capturingTransport{}
			c := newSessionClient(transport)
			c.Connection.Server.Host = net.IPv4(192, 0, 2, 10)
			// A second user on a connection has a different user key,
			// while signatures still use the key from the first user.
			signingKey := []byte("first user key!!")
			c.Connection.SigningSessionKey = bytes.Clone(signingKey)
			c.Connection.IsSigningActive = true
			c.Connection.ClientNextSendSequenceNumber = 2
			c.Session.SessionKey = []byte(test.userKey)

			for i, share := range []string{"IPC$", "files"} {
				seq := uint32(2 + 2*i)
				reply := commands.NewTreeConnectAndxResponse()
				reply.Extended = true
				reply.OptionalSupport = test.support
				transport.response = marshalResponse(t, reply)
				signing.Sign(signingKey, transport.response, seq+1)
				if err := c.TreeConnect(share); err != nil {
					t.Fatalf("TreeConnect(%q): %v", share, err)
				}
				if !signing.Verify(signingKey, transport.sent, seq) {
					t.Errorf("TreeConnect(%q) was not signed with the original connection key", share)
				}

				request := message.NewMessage()
				if err := request.Unmarshal(transport.sent); err != nil {
					t.Fatalf("unmarshal tree connect request: %v", err)
				}
				command, ok := request.Command.(*commands.TreeConnectAndxRequest)
				if !ok {
					t.Fatalf("request command = %T, want *TreeConnectAndxRequest", request.Command)
				}
				if command.Flags&0x0004 == 0 {
					t.Errorf("TreeConnect(%q) flags = %#04x, want bit 0x0004", share, command.Flags)
				}
				if !bytes.Equal(c.Session.SessionKey, want) {
					t.Errorf("user key after TreeConnect(%q) = %x, want %x", share, c.Session.SessionKey, want)
				}
			}

			if !bytes.Equal(c.Connection.SigningSessionKey, signingKey) {
				t.Error("tree connect changed the connection signing key")
			}
		})
	}
}

func TestTreeConnectOnlyProtectsKeyAfterVerifiedSuccess(t *testing.T) {
	for _, test := range []struct {
		name   string
		status nt_status.NT_STATUS
		tamper bool
	}{
		{name: "signed failure", status: nt_status.NT_STATUS_ACCESS_DENIED},
		{name: "invalid signature", tamper: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := commands.NewTreeConnectAndxResponse()
			reply.Extended = true
			reply.OptionalSupport = 0x0020
			raw := marshalResponse(t, reply)
			binary.LittleEndian.PutUint32(raw[5:9], uint32(test.status))
			key := []byte("abcdefghijklmnop")
			signing.Sign(key, raw, 3)
			if test.tamper {
				raw[signing.SecuritySignatureOffset] ^= 0x01
			}

			transport := &capturingTransport{response: raw}
			c := newSessionClient(transport)
			c.Connection.Server.Host = net.IPv4(192, 0, 2, 10)
			c.Connection.SigningSessionKey = bytes.Clone(key)
			c.Connection.IsSigningActive = true
			c.Connection.ClientNextSendSequenceNumber = 2
			c.Session.SessionKey = bytes.Clone(key)
			if err := c.TreeConnect("files"); err == nil {
				t.Fatal("TreeConnect accepted a failed or unverifiable reply")
			}
			if !bytes.Equal(c.Session.SessionKey, key) {
				t.Error("TreeConnect changed the user key after a rejected reply")
			}
		})
	}
}

func TestTreeConnectProtectsFreshKeyAfterSessionSetup(t *testing.T) {
	c := ntlmSetupClient(client.SigningStateDisabled)
	c.Connection.Server.Host = net.IPv4(192, 0, 2, 10)
	c.Session = &client.Session{
		Client:      c,
		Credentials: &credentials.Credentials{Username: "testuser", Password: "pw"},
	}

	for _, uid := range []uint16{0x0a00, 0x0b00} {
		c.Transport = &ntlmSetupServer{uid: uid}
		if err := c.Session.SessionSetup(); err != nil {
			t.Fatalf("SessionSetup: %v", err)
		}
		original := bytes.Clone(c.Session.SessionKey)
		if len(original) != 16 {
			t.Fatalf("session key length after NTLM setup = %d, want 16", len(original))
		}

		reply := commands.NewTreeConnectAndxResponse()
		reply.Extended = true
		reply.OptionalSupport = 0x0020
		c.Transport = &capturingTransport{response: marshalResponse(t, reply)}
		if err := c.TreeConnect("IPC$"); err != nil {
			t.Fatalf("TreeConnect after session setup: %v", err)
		}
		if bytes.Equal(c.Session.SessionKey, original) {
			t.Errorf("tree connect left the raw session key for UID %#04x", uid)
		}
	}
}
