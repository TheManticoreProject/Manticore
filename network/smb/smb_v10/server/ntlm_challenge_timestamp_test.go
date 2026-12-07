package server

import (
	"bytes"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/challenge"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/targetinfo"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	msdtyp "github.com/TheManticoreProject/Manticore/windows/ms-dtyp"
)

func TestServerNTLMChallengeCarriesCurrentTimestamp(t *testing.T) {
	type exchange struct {
		challenge, ntResponse []byte
		mic                   bool
	}
	captured := make(chan exchange, 1)
	_, addr := serverWithAccount(t, SigningRequired, func(cfg *Config) {
		cfg.ServerName, cfg.DomainName = "", ""
		cfg.DNSComputerName, cfg.DNSDomainName = "", ""
		cfg.OnAcceptContext = func(ctx *spnego.AcceptContext) {
			lookup := ctx.CredentialLookup
			ctx.CredentialLookup = func(domain, username string) ([16]byte, bool) {
				captured <- exchange{bytes.Clone(ctx.ChallengeMessageBytes),
					bytes.Clone(ctx.Authenticate.NtChallengeResponse), ctx.Authenticate.AnnouncesMIC()}
				return lookup(domain, username)
			}
		}
	})
	start := time.Now().Truncate(100 * time.Nanosecond)
	session := establishSession(t, addr, captureDomain, captureUsername, capturePassword, true)
	if !session.signing {
		t.Fatal("NTLM session did not negotiate signing")
	}
	echo := commands.NewEchoRequest()
	echo.EchoCount = 1
	if reply := sendOnSession(t, session, codes.SMB_COM_ECHO, echo); reply.Header.Status != 0 {
		t.Fatalf("signed ECHO returned status %#x", reply.Header.Status)
	}
	var sent exchange
	select {
	case sent = <-captured:
	default:
		t.Fatal("no authenticated NTLM exchange was recorded")
	}
	var token challenge.ChallengeMessage
	if _, err := token.Unmarshal(sent.challenge); err != nil {
		t.Fatal(err)
	}
	timestamp := targetinfo.GetTimestamp(token.TargetInfo)
	var filetime msdtyp.FILETIME
	if _, err := filetime.Unmarshal(timestamp); err != nil || len(timestamp) != 8 {
		t.Fatalf("CHALLENGE timestamp is %x, want an eight-byte FILETIME", timestamp)
	}
	if got := filetime.GetTime(); got.Before(start) || got.After(time.Now()) {
		t.Errorf("CHALLENGE timestamp %s is outside the exchange", got)
	}
	// NTProofStr is 16 bytes, followed by eight bytes before the blob timestamp.
	if len(sent.ntResponse) < 32 || !bytes.Equal(sent.ntResponse[24:32], timestamp) || !sent.mic {
		t.Error("AUTHENTICATE did not confirm the challenge timestamp and announce its MIC")
	}
}
