package ms_tsch

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/authenticate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestTaskSchedulerPacketPrivacyPreservesConfiguredCredentials(t *testing.T) {
	creds, err := credentials.NewCredentials("LAB", "alice", "fixture-password", "")
	if err != nil {
		t.Fatal(err)
	}
	ntlm := flags.NTLMSSP_NEGOTIATE_UNICODE | flags.NTLMSSP_REQUEST_TARGET |
		flags.NTLMSSP_NEGOTIATE_SIGN | flags.NTLMSSP_NEGOTIATE_SEAL |
		flags.NTLMSSP_NEGOTIATE_NTLM | flags.NTLMSSP_NEGOTIATE_EXTENDED_SESSIONSECURITY |
		flags.NTLMSSP_NEGOTIATE_128
	offer, err := negotiate.CreateNegotiateMessage("", "", ntlm, nil)
	if err != nil {
		t.Fatal(err)
	}
	serverChallenge, err := challenge.CreateChallengeMessage(offer, [8]byte{1, 2, 3, 4}, "LAB", challenge.TargetTypeDomain, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := serverChallenge.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ack := pdu.BindAck{
		MaxXmitFrag: 4280, MaxRecvFrag: 4280,
		Results:    []pdu.PresentationResult{{Result: pdu.ResultAcceptance, TransferSyntax: syntax.NDRTransferSyntax()}},
		SecTrailer: pdu.SecTrailer{AuthType: pdu.AuthTypeNTLMSSP, AuthLevel: pdu.AuthLevelPktPrivacy},
		AuthValue:  token,
	}
	reply, err := ack.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	wire := &fakeTransport{}
	wire.queue(reply)
	scheduler := New(&privacyTestPipeDialer{transport: wire})
	defer scheduler.Close()
	if err := scheduler.SetPacketPrivacy(creds); err != nil {
		t.Fatal(err)
	}
	creds.Username, creds.Password = "", ""
	if err := scheduler.Connect(); err != nil {
		t.Fatal(err)
	}
	if len(wire.sent) != 2 {
		t.Fatalf("sent %d PDUs, want BIND and AUTH3", len(wire.sent))
	}
	_, authToken, err := pdu.ExtractAuthVerifier(wire.sent[1])
	if err != nil {
		t.Fatal(err)
	}
	var auth authenticate.AuthenticateMessage
	if _, err := auth.Unmarshal(authToken); err != nil {
		t.Fatal(err)
	}
	if auth.IsAnonymous() || len(auth.NtChallengeResponse) == 0 {
		t.Fatal("configured packet privacy accepted an anonymous authentication context")
	}
}
