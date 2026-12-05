package client

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/securitymode"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestSessionSetupVerifiesSPNEGOCompletionMIC(t *testing.T) {
	for _, tc := range []struct {
		name        string
		omitMIC     bool
		corrupt     bool
		guest       bool
		requestBody bool
		replyFlag   bool
		wantError   string
	}{
		{name: "valid"},
		{name: "omitted", omitMIC: true},
		{name: "corrupt", corrupt: true, wantError: "mechListMIC"},
		{name: "guest without a usable key", corrupt: true, guest: true},
		{name: "request instead of response", corrupt: true, requestBody: true, wantError: "unexpected SESSION_SETUP response command"},
		{name: "request body with response flag", corrupt: true, requestBody: true, replyFlag: true, wantError: "SESSION_SETUP Response structure size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &smb2MICCompletionServer{
				t: t, omitMIC: tc.omitMIC, corrupt: tc.corrupt, guest: tc.guest,
				requestBody: tc.requestBody, replyFlag: tc.replyFlag,
			}
			c := newTestClient(&server.fakeTransport)
			c.Transport = server
			c.Connection.Dialect = dialects.SMB2_DIALECT_3_1_1
			c.Connection.Server.SecurityMode = securitymode.SMB2_NEGOTIATE_SIGNING_ENABLED

			err := c.SessionSetup(&credentials.Credentials{Domain: "LAB", Username: "alice", Password: "pw"})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("SessionSetup() = %v, want an error containing %q", err, tc.wantError)
				}
				if c.Session != nil || len(c.Connection.SessionTable) != 0 {
					t.Fatal("SessionSetup left an authenticated session after a failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Session == nil || c.Session.IsGuest != tc.guest || c.Session.SigningActive == tc.guest {
				t.Fatal("SessionSetup did not install the expected session")
			}
		})
	}
}

type smb2MICCompletionServer struct {
	fakeTransport
	t           *testing.T
	accept      *spnego.AcceptContext
	preauthHash []byte
	omitMIC     bool
	corrupt     bool
	guest       bool
	requestBody bool
	replyFlag   bool
}

func (s *smb2MICCompletionServer) Send(wire []byte) (int, error) {
	n, err := s.fakeTransport.Send(wire)
	if err != nil {
		return n, err
	}
	msg := message.NewMessage()
	if _, err := msg.Unmarshal(wire); err != nil {
		return 0, err
	}
	request := msg.Command.(*commands.SessionSetupRequest)
	reply := commands.NewSessionSetupResponse()
	const sessionID = 0x4242
	s.preauthHash = security.PreauthUpdate(s.preauthHash, wire)
	if s.accept == nil {
		s.accept = spnego.NewAcceptContext("LAB", challenge.TargetTypeDomain, nil)
		s.accept.CredentialLookup = func(domain, user string) ([16]byte, bool) {
			return nt.NTHash("pw"), domain == "LAB" && user == "alice"
		}
		reply.SecurityBuffer, err = s.accept.AcceptNegotiateToken(request.SecurityBuffer)
		if err != nil {
			return 0, err
		}
		response := cannedResponseWithMessageId(s.t, reply, ntStatusMoreProcessingRequired, 0, sessionID, msg.Header.MessageId)
		s.preauthHash = security.PreauthUpdate(s.preauthHash, response)
		s.responses = append(s.responses, response)
		return n, nil
	}

	if err := s.accept.AcceptAuthenticateToken(request.SecurityBuffer); err != nil {
		return 0, err
	}
	if err := s.accept.Verify(); err != nil {
		return 0, err
	}
	token, err := s.accept.CompletionToken()
	if err != nil {
		return 0, err
	}
	var blob spnego.SecurityBlob
	if _, err := blob.Unmarshal(token); err != nil {
		return 0, err
	}
	var resp spnego.NegTokenResp
	if _, err := resp.Unmarshal(blob.Data); err != nil {
		return 0, err
	}
	if len(resp.MechListMIC) != 16 {
		return 0, fmt.Errorf("fixture completion MIC length is %d, want 16", len(resp.MechListMIC))
	}
	if s.corrupt {
		resp.MechListMIC[4] ^= 1
	}
	if s.omitMIC {
		resp.MechListMIC = nil
	}
	blob.Data, err = resp.Marshal()
	if err != nil {
		return 0, err
	}
	reply.SecurityBuffer, err = blob.Marshal()
	if err != nil {
		return 0, err
	}

	if s.guest {
		reply.SessionFlags = commands.SMB2_SESSION_FLAG_IS_GUEST
	}
	var response []byte
	if s.requestBody {
		wrongReply := message.NewMessage()
		wrongReply.Header.MessageId = msg.Header.MessageId
		wrongReply.Header.SessionId = sessionID
		body := commands.NewSessionSetupRequest()
		if s.replyFlag {
			wrongReply.Header.AddFlags(flags.SMB2_FLAGS_SERVER_TO_REDIR)
			// A request's binding flag occupies the same offset as the response's guest flag.
			body.Flags = commands.SMB2_SESSION_FLAG_BINDING
		}
		body.SecurityBuffer = reply.SecurityBuffer
		wrongReply.SetCommand(body)
		response, err = wrongReply.Marshal()
		if err != nil {
			return 0, err
		}
	} else {
		response = cannedResponseWithMessageId(s.t, reply, 0, 0, sessionID, msg.Header.MessageId)
	}
	if !s.guest {
		dialect := dialects.SMB2_DIALECT_3_1_1
		keys := security.DeriveKeys(s.accept.SessionKey, dialect, s.preauthHash, 0)
		security.Sign(dialect, -1, keys.Signing, response)
	}
	s.responses = append(s.responses, response)
	return n, nil
}
