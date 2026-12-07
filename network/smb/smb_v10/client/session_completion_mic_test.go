package client_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/signing"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestSessionSetupVerifiesSPNEGOCompletionMIC(t *testing.T) {
	for _, tc := range []struct {
		name      string
		omitMIC   bool
		corrupt   bool
		guest     bool
		wantError bool
	}{
		{name: "valid"},
		{name: "omitted", omitMIC: true},
		{name: "corrupt", corrupt: true, wantError: true},
		{name: "guest without a usable key", corrupt: true, guest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signingState := client.SigningStateRequired
			if tc.guest {
				signingState = client.SigningStateDisabled
			}
			c := ntlmSetupClient(signingState)
			server := &smb1MICCompletionServer{
				ntlmSetupServer: ntlmSetupServer{uid: 0x0A00},
				omitMIC:         tc.omitMIC,
				corrupt:         tc.corrupt,
				guest:           tc.guest,
			}
			c.Transport = server

			err := c.SessionSetup(&credentials.Credentials{Domain: "LAB", Username: "alice", Password: "pw"})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "mechListMIC") {
					t.Fatalf("SessionSetup() = %v, want a MIC verification failure", err)
				}
				if c.Session != nil || len(c.Connection.SessionTable) != 0 ||
					c.Connection.IsSigningActive || len(c.Connection.SigningSessionKey) != 0 {
					t.Fatal("SessionSetup left an authenticated or signed session after a MIC failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Session == nil || c.Session.Guest != tc.guest || c.Connection.IsSigningActive == tc.guest {
				t.Fatal("SessionSetup did not install the expected session")
			}
		})
	}
}

type smb1MICCompletionServer struct {
	ntlmSetupServer
	omitMIC bool
	corrupt bool
	guest   bool
}

func (s *smb1MICCompletionServer) Send(wire []byte) (int, error) {
	n, err := s.ntlmSetupServer.Send(wire)
	if err != nil || len(s.setups) != 2 {
		return n, err
	}
	s.accept.CredentialLookup = func(domain, user string) ([16]byte, bool) {
		return nt.NTHash("pw"), domain == "LAB" && user == "alice"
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
	token, err = blob.Marshal()
	if err != nil {
		return 0, err
	}

	reply := message.NewMessage()
	if err := reply.Unmarshal(s.pending); err != nil {
		return 0, err
	}
	setup := commands.NewSessionSetupAndxResponse()
	setup.SecurityBlob = token
	if s.guest {
		setup.Action |= commands.SMB_SETUP_GUEST
	}
	reply.Command = setup
	s.pending, err = reply.Marshal()
	if err != nil {
		return 0, err
	}
	if !s.guest {
		signing.Sign(s.accept.SessionKey, s.pending, 1)
	}
	return n, nil
}
