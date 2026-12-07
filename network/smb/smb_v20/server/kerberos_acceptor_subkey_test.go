package server_test

import (
	"bytes"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	kerberos "github.com/TheManticoreProject/Manticore/network/kerberos/v5"
	kerbcrypto "github.com/TheManticoreProject/Manticore/network/kerberos/v5/crypto"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/securitymode"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
)

func TestKerberosSessionAcceptorSubkey(t *testing.T) {
	tests := []struct {
		name      string
		etype     int
		mutual    bool
		wantFresh bool
	}{
		{"AES128", messages.ETypeAES128CTSHMACSHA196, true, true},
		{"AES256", messages.ETypeAES256CTSHMACSHA196, true, true},
		{"AES128 SHA2", messages.ETypeAES128CTSHMACSHA256, true, true},
		{"AES256 SHA2", messages.ETypeAES256CTSHMACSHA384, true, true},
		{"RC4", messages.ETypeRC4HMAC, true, false},
		{"non-mutual AES256", messages.ETypeAES256CTSHMACSHA196, false, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			const realm = "LAB.LOCAL"
			const dialect = dialects.SMB2_DIALECT_2_1_0
			keyLen := kerbcrypto.KeyLen(test.etype)
			serviceKey := bytes.Repeat([]byte{0x5a}, keyLen)
			initiatorKey := bytes.Repeat([]byte{0x72}, keyLen)
			ticket, err := kerberos.ForgeSilver(kerberos.ForgeOptions{
				Realm: realm, Username: "alice", DomainSID: "S-1-5-21-1-2-3", UserRID: 1104,
				Key: serviceKey, KeyEType: test.etype, SessionEType: test.etype,
			}, "cifs/filesrv.lab.local")
			if err != nil {
				t.Fatal(err)
			}
			_, port := startServer(t, server.Config{RequireSigning: true, Kerberos: &gssapi.AcceptOptions{
				ServiceName:  ticket.Ticket.SName,
				ServiceRealm: realm,
				Keys:         []gssapi.ServiceKey{{EType: test.etype, Key: serviceKey}},
			}})

			token, context, err := gssapi.InitSecContext(gssapi.InitOptions{
				TicketRaw: ticket.TicketRaw, SessionKey: ticket.SessionKey, SessionEType: test.etype,
				ClientName: ticket.CredInfo.PName, ClientRealm: realm, Mutual: test.mutual,
				SubKey: initiatorKey, SubKeyEType: test.etype,
			})
			if err != nil {
				t.Fatal(err)
			}
			ip := net.IPv4(127, 0, 0, 1)
			c := client.NewClientUsingTCPTransport(ip, port)
			c.Profile = c.Profile.Clone()
			c.Profile.Dialects = []dialects.Dialect{dialect}
			t.Cleanup(func() { _ = c.Disconnect() })
			if err := c.Connect(ip, port); err != nil {
				t.Fatal(err)
			}
			request := commands.NewSessionSetupRequest()
			request.SecurityMode = securitymode.SMB2_NEGOTIATE_SIGNING_REQUIRED
			request.SecurityBuffer, err = spnego.CreateNegTokenInitKerberos(token)
			if err != nil {
				t.Fatal(err)
			}
			response, _ := sendKerberosSubkeyTestRequest(t, c, c.NewRequest(request), nil)
			body, ok := response.Command.(*commands.SessionSetupResponse)
			if !ok {
				t.Fatalf("SESSION_SETUP response type %T", response.Command)
			}
			var blob spnego.SecurityBlob
			if _, err := blob.Unmarshal(body.SecurityBuffer); err != nil {
				t.Fatal(err)
			}
			var auth spnego.NegTokenResp
			if _, err := auth.Unmarshal(blob.Data); err != nil {
				t.Fatal(err)
			}
			if test.mutual {
				if err := context.AcceptAPRep(auth.ResponseToken); err != nil {
					t.Fatalf("AP-REP verification: %v", err)
				}
			} else if len(auth.ResponseToken) != 0 {
				t.Fatal("non-mutual session returned an AP-REP")
			}
			if len(context.SubKey) != keyLen || context.SubKeyEType != test.etype {
				t.Fatalf("GSS subkey length %d and etype %d, want %d and %d", len(context.SubKey), context.SubKeyEType, keyLen, test.etype)
			}
			if test.wantFresh {
				if bytes.Equal(context.SubKey, initiatorKey) || bytes.Equal(context.SubKey, ticket.SessionKey) {
					t.Fatal("AP-REP did not establish a fresh acceptor subkey")
				}
			} else if !bytes.Equal(context.SubKey, initiatorKey) {
				t.Fatal("session did not retain the initiator subkey")
			}

			echo := c.NewRequest(commands.NewEchoRequest())
			echo.Header.SessionId = response.Header.SessionId
			signed, wire := sendKerberosSubkeyTestRequest(t, c, echo, context.SubKey[:16])
			if !signed.Header.Flags.IsSigned() || !security.Verify(dialect, 0, context.SubKey[:16], wire) {
				t.Fatal("server response did not verify with the established GSS subkey")
			}
		})
	}
}

func sendKerberosSubkeyTestRequest(t *testing.T, c *client.Client, request *message.Message, key []byte) (*message.Message, []byte) {
	t.Helper()
	wire, err := request.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if len(key) > 0 {
		security.Sign(c.Connection.Dialect, 0, key, wire)
	}
	if _, err := c.Transport.Send(wire); err != nil {
		t.Fatal(err)
	}
	wire, err = c.Transport.Receive()
	if err != nil {
		t.Fatal(err)
	}
	response := message.NewMessage()
	if _, err := response.Unmarshal(wire); err != nil {
		t.Fatal(err)
	}
	if response.Header.Status != 0 {
		t.Fatalf("%s status %#x", request.Header.Command, response.Header.Status)
	}
	return response, wire
}
