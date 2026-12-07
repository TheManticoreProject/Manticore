package server_test

import (
	"bytes"
	"net"
	"net/netip"
	"reflect"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	ntlmflags "github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/securitymode"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func TestSMB3AlternateChannelBinding(t *testing.T) {
	for _, dialect := range []dialects.Dialect{dialects.SMB2_DIALECT_3_0_0, dialects.SMB2_DIALECT_3_0_2, dialects.SMB2_DIALECT_3_1_1} {
		t.Run(dialect.String(), func(t *testing.T) {
			testAlternateChannelBinding(t, dialect, false)
		})
	}
	t.Run("encrypted SMB 3.1.1", func(t *testing.T) {
		testAlternateChannelBinding(t, dialects.SMB2_DIALECT_3_1_1, true)
	})
}

func TestSMB3AlternateChannelReusesLoggedOffSessionSlot(t *testing.T) {
	const dialect = dialects.SMB2_DIALECT_3_1_1
	config := server.Config{MaxSessionsPerConnection: 1}
	configureBindingTest(&config)
	_, port := startServer(t, config)
	for _, complete := range []bool{false, true} {
		name := "pending binding"
		if complete {
			name = "established binding"
		}
		t.Run(name, func(t *testing.T) {
			primary, err := dial(t, port, dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			alternate := openAlternateTestConnection(t, port, dialect, primary.ClientGuid)
			id, key := primary.Session.SessionId, primary.Session.SigningKey
			auth, req := newBindingTestAuth(t, "alice")
			status, _, reply := alternateChannelExchange(t, alternate, 1, id, 0, key, req, nil)
			if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
				t.Fatalf("initial binding did not reach authentication: %s", status)
			}
			if complete {
				req.SecurityBuffer = bindingTestAuthenticate(t, auth, reply)
				if status, _, _ := alternateChannelExchange(t, alternate, 2, id, 0, key, req, nil); status != nt_status.NT_STATUS_SUCCESS {
					t.Fatalf("initial binding did not complete: %s", status)
				}
				_, duplicate := newBindingTestAuth(t, "alice")
				if status, _, _ := alternateChannelExchange(t, alternate, 3, id, 0, key, duplicate, nil); status != nt_status.NT_STATUS_REQUEST_NOT_ACCEPTED {
					t.Fatalf("an already bound channel accepted a duplicate binding: %s", status)
				}
			}
			if err := primary.Logoff(); err != nil {
				t.Fatal(err)
			}
			if complete {
				_, retry := newBindingTestAuth(t, "alice")
				if status, _, _ := alternateChannelExchange(t, alternate, 4, id, 0, key, retry, nil); status != nt_status.NT_STATUS_USER_SESSION_DELETED {
					t.Fatalf("binding retry for a logged-off session returned %s, want STATUS_USER_SESSION_DELETED", status)
				}
			}
			creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := primary.SessionSetup(creds); err != nil {
				t.Fatal(err)
			}
			_, req = newBindingTestAuth(t, "alice")
			status, _, _ = alternateChannelExchange(t, alternate, 5, primary.Session.SessionId, 0, primary.Session.SigningKey, req, nil)
			if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
				t.Fatalf("logged-off session still occupied the alternate channel's only session slot: %s", status)
			}
		})
	}
}

func testAlternateChannelBinding(t *testing.T, dialect dialects.Dialect, encrypted bool) {
	t.Helper()
	config := server.Config{
		RequireEncryption: encrypted, MaxLocksPerConnection: 1, MaxOpensPerConnection: 1,
		Authenticator: smb1.StaticAccounts(
			smb1.Account{Domain: "LAB", Username: "alice", NTHash: nt.NTHash("Passw0rd!")},
			smb1.Account{Domain: "LAB", Username: "bob", NTHash: nt.NTHash("Passw0rd!")},
		),
	}
	configureBindingTest(&config)
	_, port := startServer(t, config)
	primary, err := dial(t, port, dialect, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	fileID, err := primary.CreateFile("hello.txt", fileflags.GENERIC_READ, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := primary.Lock(fileID, 0, 1, false, true); err != nil {
		t.Fatal(err)
	}
	alternate := openAlternateTestConnection(t, port, dialect, primary.ClientGuid)

	auth, req := newBindingTestAuth(t, "alice")
	sid, tid := primary.Session.SessionId, primary.Session.TreeId
	primaryKey := primary.Session.SigningKey
	read := commands.NewReadRequest()
	read.FileId, read.Length = fileID, 11
	readStatus, _, _ := alternateChannelExchange(t, alternate, 1, sid, tid, primaryKey, read, nil)
	if readStatus != nt_status.NT_STATUS_USER_SESSION_DELETED {
		t.Fatalf("unbound connection used a session handle: %s", readStatus)
	}
	status, wire, reply := alternateChannelExchange(t, alternate, 2, sid, 0, primaryKey, req, nil)
	if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
		t.Fatalf("signed alternate-channel binding returned %s, want STATUS_MORE_PROCESSING_REQUIRED", status)
	}
	if !security.Verify(alternate.Connection.Dialect, alternate.Connection.SigningAlgorithmId, primaryKey, reply) {
		t.Fatal("binding challenge did not use the existing session signing key")
	}
	wrongGUID := primary.ClientGuid
	wrongGUID[0] ^= 1
	foreign := openAlternateTestConnection(t, port, dialect, wrongGUID)
	if status, _, _ := alternateChannelExchange(t, foreign, 1, sid, 0, primaryKey, req, nil); status != nt_status.NT_STATUS_USER_SESSION_DELETED {
		t.Fatalf("binding with a different client GUID returned %s", status)
	}
	wrongKey := bytes.Clone(primaryKey)
	wrongKey[0] ^= 1
	if status, _, _ := alternateChannelExchange(t, alternate, 3, sid, 0, wrongKey, req, nil); status != nt_status.NT_STATUS_ACCESS_DENIED {
		t.Fatalf("binding with an invalid session signature returned %s", status)
	}
	sessionHash := security.PreauthUpdate(alternate.Connection.PreauthIntegrityHashValue, wire)
	sessionHash = security.PreauthUpdate(sessionHash, reply)

	req.SecurityBuffer = bindingTestAuthenticate(t, auth, reply)
	status, wire, reply = alternateChannelExchange(t, alternate, 4, sid, 0, primaryKey, req, nil)
	if status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("alternate-channel authentication returned %s", status)
	}
	completed := commands.NewSessionSetupResponse()
	if _, err := completed.Unmarshal(reply[header.SMB2_HEADER_SIZE:]); err != nil ||
		(completed.SessionFlags&commands.SMB2_SESSION_FLAG_ENCRYPT_DATA != 0) != encrypted {
		t.Fatalf("alternate channel did not preserve the session encryption policy: %v", err)
	}
	sessionHash = security.PreauthUpdate(sessionHash, wire)
	fullKey := auth.GetSessionKey()
	channelKey := security.DeriveKeysWithFullSessionKey(fullKey[:16], fullKey, alternate.Connection.Dialect, sessionHash, alternate.Connection.Cipher).Signing
	if bytes.Equal(channelKey, primaryKey) || !security.Verify(alternate.Connection.Dialect, alternate.Connection.SigningAlgorithmId, channelKey, reply) {
		t.Fatal("binding success did not authenticate with its own channel key and transcript")
	}
	if status, _, _ := alternateChannelExchange(t, alternate, 5, sid, tid, primaryKey, read, nil); status != nt_status.NT_STATUS_ACCESS_DENIED {
		t.Fatalf("bound connection accepted a read signed with the original session key: %s", status)
	}
	if status, _, _ := alternateChannelExchange(t, alternate, 6, sid, tid, nil, read, nil); status != nt_status.NT_STATUS_ACCESS_DENIED {
		t.Fatalf("bound connection accepted an unsigned read: %s", status)
	}

	other := openAlternateTestConnection(t, port, dialect, primary.ClientGuid)
	bob, otherReq := newBindingTestAuth(t, "bob")
	status, _, challenge := alternateChannelExchange(t, other, 1, sid, 0, primaryKey, otherReq, nil)
	if status != nt_status.NT_STATUS_MORE_PROCESSING_REQUIRED {
		t.Fatalf("different-user control did not reach authentication: %s", status)
	}
	otherReq.SecurityBuffer = bindingTestAuthenticate(t, bob, challenge)
	if status, _, _ := alternateChannelExchange(t, other, 2, sid, 0, primaryKey, otherReq, nil); status != nt_status.NT_STATUS_NOT_SUPPORTED {
		t.Fatalf("valid credentials for a different account bound the session: %s", status)
	}
	if err := primary.Transport.Close(); err != nil {
		t.Fatal(err)
	}
	var encryption *client.Session
	if encrypted {
		encryption = primary.Session
	}
	connect := commands.NewTreeConnectRequest()
	connect.Path = `\\127.0.0.1\files`
	status, _, reply = alternateChannelExchange(t, alternate, 7, sid, 0, channelKey, connect, encryption)
	treeReply := header.NewHeader()
	if _, err := treeReply.Unmarshal(reply); err != nil || status != nt_status.NT_STATUS_SUCCESS || treeReply.TreeId == 0 || treeReply.TreeId == tid {
		t.Fatalf("new tree on alternate channel reused the original tree ID: %s, %v", status, err)
	}
	status, _, reply = alternateChannelExchange(t, alternate, 8, sid, tid, channelKey, read, encryption)
	if status != nt_status.NT_STATUS_SUCCESS ||
		(!encrypted && !security.Verify(alternate.Connection.Dialect, alternate.Connection.SigningAlgorithmId, channelKey, reply)) {
		t.Fatalf("alternate channel did not preserve the file handle: %s", status)
	}
	result := commands.NewReadResponse()
	if _, err := result.Unmarshal(reply[header.SMB2_HEADER_SIZE:]); err != nil || string(result.Data) != "hello world" {
		t.Fatalf("shared handle reply = %q, %v", result.Data, err)
	}
	anotherOpen := commands.NewCreateRequest()
	anotherOpen.Name, anotherOpen.ImpersonationLevel = "hello.txt", 2
	anotherOpen.DesiredAccess, anotherOpen.ShareAccess = fileflags.FILE_READ_DATA, fileflags.FILE_SHARE_READ
	anotherOpen.CreateDisposition = fileflags.FILE_OPEN
	if status, _, _ := alternateChannelExchange(t, alternate, 9, sid, treeReply.TreeId, channelKey, anotherOpen, encryption); status != nt_status.NT_STATUS_INSUFFICIENT_RESOURCES {
		t.Fatalf("alternate channel ignored the existing open budget: %s", status)
	}
	lock := commands.NewLockRequest()
	lock.FileId = fileID
	lock.Locks = []commands.LockElement{{Offset: 2, Length: 1, Flags: commands.SMB2_LOCKFLAG_SHARED_LOCK | commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY}}
	if status, _, _ := alternateChannelExchange(t, alternate, 10, sid, tid, channelKey, lock, encryption); status != nt_status.NT_STATUS_INSUFFICIENT_RESOURCES {
		t.Fatalf("alternate channel ignored the primary channel's held lock budget: %s", status)
	}
	lock.Locks = []commands.LockElement{{Offset: 0, Length: 1, Flags: commands.SMB2_LOCKFLAG_UNLOCK}}
	if status, _, _ := alternateChannelExchange(t, alternate, 11, sid, tid, channelKey, lock, encryption); status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("alternate channel could not release the primary channel's lock: %s", status)
	}
	lock.Locks = []commands.LockElement{{Offset: 2, Length: 1, Flags: commands.SMB2_LOCKFLAG_SHARED_LOCK | commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY}}
	if status, _, _ := alternateChannelExchange(t, alternate, 12, sid, tid, channelKey, lock, encryption); status != nt_status.NT_STATUS_SUCCESS {
		t.Fatalf("alternate channel could not reuse the released lock slot: %s", status)
	}
	status, _, reply = alternateChannelExchange(t, alternate, 13, sid, 0, channelKey, commands.NewLogoffRequest(), encryption)
	if status != nt_status.NT_STATUS_SUCCESS ||
		(!encrypted && !security.Verify(alternate.Connection.Dialect, alternate.Connection.SigningAlgorithmId, channelKey, reply)) {
		t.Fatalf("alternate LOGOFF was refused or signed with the wrong key: %s", status)
	}
	if status, _, _ := alternateChannelExchange(t, alternate, 14, sid, tid, channelKey, read, nil); status != nt_status.NT_STATUS_USER_SESSION_DELETED {
		t.Fatalf("a closed multichannel session still read its open: %s", status)
	}
}

func newBindingTestAuth(t *testing.T, user string) (*spnego.AuthContext, *commands.SessionSetupRequest) {
	t.Helper()
	auth := spnego.NewAuthContext(spnego.AuthTypeNTLM, "LAB", user, "Passw0rd!", "CLIENT", true)
	auth.OmitNTLMNegotiateIdentity = true
	token, err := auth.CreateNegotiateToken(ntlmflags.NTLMSSP_NEGOTIATE_UNICODE|ntlmflags.NTLMSSP_NEGOTIATE_NTLM|
		ntlmflags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY|ntlmflags.NTLMSSP_NEGOTIATE_SIGN|
		ntlmflags.NTLMSSP_NEGOTIATE_ALWAYS_SIGN|ntlmflags.NTLMSSP_NEGOTIATE_128|ntlmflags.NTLMSSP_NEGOTIATE_KEY_EXCH, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := commands.NewSessionSetupRequest()
	req.Flags = commands.SMB2_SESSION_FLAG_BINDING
	req.SecurityMode = securitymode.SMB2_NEGOTIATE_SIGNING_ENABLED
	req.SecurityBuffer = token
	return auth, req
}

func bindingTestAuthenticate(t *testing.T, auth *spnego.AuthContext, reply []byte) []byte {
	t.Helper()
	challenge := commands.NewSessionSetupResponse()
	if _, err := challenge.Unmarshal(reply[header.SMB2_HEADER_SIZE:]); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateAuthenticateTokenFromChallengeToken(challenge.SecurityBuffer)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func openAlternateTestConnection(t *testing.T, port int, dialect dialects.Dialect, clientGUID [16]byte) *client.Client {
	t.Helper()
	ip := net.IPv4(127, 0, 0, 1)
	c := client.NewClientUsingTCPTransport(ip, port)
	c.ClientGuid = clientGUID
	c.Profile = c.Profile.Clone()
	c.Profile.Dialects = []dialects.Dialect{dialect}
	if err := c.Connect(ip, port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Disconnect() })
	return c
}

func alternateChannelExchange(t *testing.T, c *client.Client, messageID, sessionID uint64, treeID uint32, key []byte,
	command command_interface.CommandInterface, encryption *client.Session,
) (nt_status.NT_STATUS, []byte, []byte) {
	t.Helper()
	msg := message.NewMessage()
	msg.SetCommand(command)
	msg.Header.MessageId, msg.Header.SessionId, msg.Header.TreeId = messageID, sessionID, treeID
	msg.Header.Credit, msg.Header.CreditCharge = 8, 1
	wire, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	frame := wire
	if encryption == nil && key != nil {
		security.Sign(c.Connection.Dialect, c.Connection.SigningAlgorithmId, key, wire)
	} else if encryption != nil {
		frame, err = security.Encrypt(c.Connection.Cipher, encryption.EncryptionKey, sessionID, 1000+messageID, wire)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Transport.Send(frame); err != nil {
		t.Fatal(err)
	}
	reply, err := c.Transport.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if encryption != nil {
		reply, err = security.Decrypt(c.Connection.Cipher, encryption.DecryptionKey, reply)
		if err != nil {
			t.Fatal(err)
		}
	}
	h := header.NewHeader()
	if _, err := h.Unmarshal(reply); err != nil {
		t.Fatal(err)
	}
	if h.SessionId != sessionID || h.MessageId != messageID {
		t.Fatal("alternate response did not match the request")
	}
	return nt_status.NT_STATUS(h.Status), wire, reply
}

func configureBindingTest(config *server.Config) {
	// Let the wire regression run on main before the option exists.
	if option := reflect.ValueOf(config).Elem().FieldByName("EnableMultiChannel"); option.IsValid() {
		option.SetBool(true)
	}
	setTestNetworkInterfaces(config, []advertisedInterface{{1, netip.MustParseAddr("127.0.0.1"), 1_000_000_000, false}})
}
