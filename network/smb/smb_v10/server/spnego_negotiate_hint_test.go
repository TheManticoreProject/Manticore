package server

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
)

func TestSMB1NegotiateReturnsServerSPNEGOHint(t *testing.T) {
	_, addr := testServer(t)
	client := dialServer(t, addr)

	req := newRequest(codes.SMB_COM_NEGOTIATE)
	req.Header.Flags2 |= flags2.FLAGS2_EXTENDED_SECURITY
	cmd := commands.NewNegotiateRequest()
	cmd.Dialects.AddDialect(dialects.DIALECT_NT_LM_0_12)
	req.AddCommand(cmd)
	sendRequest(t, client, req)

	resp, _ := receiveResponse(t, client)
	if resp.Header.Status != 0 {
		t.Fatalf("NEGOTIATE status = %#x", resp.Header.Status)
	}
	answer, ok := resp.Command.(*commands.NegotiateResponse)
	if !ok {
		t.Fatalf("NEGOTIATE response is %T", resp.Command)
	}

	// GSS SPNEGO initial token, one NTLM OID, and the MS-SPNG example's
	// negHints context tag containing a GeneralString.
	want, err := hex.DecodeString("604806062b0601050502a03e303ca00e300c060a2b06010401823702020aa32a3028a0261b24")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, "not_defined_in_RFC4178@please_ignore"...)
	if !bytes.Equal(answer.SecurityBlob, want) {
		t.Errorf("NEGOTIATE security blob = %x, want %x", answer.SecurityBlob, want)
	}
}
