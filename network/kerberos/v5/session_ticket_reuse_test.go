package kerberos

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	kerbcrypto "github.com/TheManticoreProject/Manticore/network/kerberos/v5/crypto"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

func TestCredentialBackedSessionsReuseValidTicket(t *testing.T) {
	const etype = messages.ETypeAES256CTSHMACSHA196
	const spn = "cifs/files.corp.local"
	const nonce = 12345
	client := NewClient("alice", "CORP.LOCAL", "").WithPassword("unit-test-password")
	t.Cleanup(client.Destroy)
	salt := client.cred.DefaultSalt()
	passwordKey, err := client.cred.Key(etype, salt, nil)
	if err != nil {
		t.Fatal(err)
	}
	tgtKey := bytes.Repeat([]byte{0x42}, 32)
	asReply := buildASRep(t, etype, passwordKey, nonce, tgtKey)
	if err := client.processASRep(asReply, etype, salt, nil, nonce); err != nil {
		t.Fatal(err)
	}
	issued := client.now().Truncate(time.Second)
	client.tgtEnc.EndTime = issued.Add(4 * time.Hour)
	serviceKey := bytes.Repeat([]byte{0x23}, 32)
	client.kdcHost = startSessionTicketTestKDC(t, issued, tgtKey, serviceKey)

	initMechanism := func(mechanism *SPNEGOMechanism) messages.APReq {
		t.Helper()
		token, err := mechanism.InitToken()
		if err != nil {
			t.Fatal(err)
		}
		id, raw, err := gssapi.UnwrapToken(token)
		if err != nil || id != gssapi.TokIDAPReq {
			t.Fatalf("expected a GSS AP-REQ: id %v, error %v", id, err)
		}
		var request messages.APReq
		if _, err := request.Unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		return request
	}
	initSession := func(target string) messages.APReq {
		return initMechanism(NewSPNEGOMechanism(client, target))
	}

	first := initSession(spn)
	second := initSession(spn)
	if !bytes.Equal(first.TicketRaw, second.TicketRaw) {
		t.Error("new session requested a second service ticket while the first was valid")
	}
	authenticator := func(request messages.APReq) messages.Authenticator {
		t.Helper()
		plain, err := kerbcrypto.Decrypt(etype, serviceKey, kerbcrypto.KeyUsageAPReqAuthen, request.Authenticator.Cipher)
		if err != nil {
			t.Fatal(err)
		}
		var auth messages.Authenticator
		if _, err := auth.Unmarshal(plain); err != nil {
			t.Fatal(err)
		}
		return auth
	}
	firstAuth, secondAuth := authenticator(first), authenticator(second)
	if firstAuth.CTime.Equal(secondAuth.CTime) && firstAuth.CUSec == secondAuth.CUSec {
		t.Error("new session repeated the authenticator time and microsecond value")
	}
	if firstAuth.SubKey == nil || secondAuth.SubKey == nil || bytes.Equal(firstAuth.SubKey.KeyValue, secondAuth.SubKey.KeyValue) {
		t.Error("new session did not assert a distinct subkey")
	}

	other := initSession("cifs/other.corp.local")
	if got := other.Ticket.SName.NameString[1]; got != "other.corp.local" {
		t.Errorf("different SPN received a ticket for %s", got)
	}
	_, fresh, freshKey, _, err := client.GetTGS(spn, true)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(fresh, first.TicketRaw) {
		t.Error("explicit ticket acquisition reused a session ticket")
	}
	if got := initSession(spn).TicketRaw; !bytes.Equal(got, fresh) {
		t.Error("explicit PAC ticket acquisition did not replace the cached ticket")
	}
	saved := bytes.Clone(fresh)
	clear(fresh)
	clear(freshKey)
	if _, _, _, _, err := client.GetTGS(spn, false); err != nil {
		t.Fatal(err)
	}
	afterExplicitAcquisition := initSession(spn)
	if !bytes.Equal(afterExplicitAcquisition.TicketRaw, saved) {
		t.Error("caller buffers or a PAC-less request changed the cached PAC ticket")
	}
	_ = authenticator(afterExplicitAcquisition)
	for _, code := range []int{32, 44} { // KRB_AP_ERR_TKT_EXPIRED and KRB_AP_ERR_BADKEYVER
		mechanism := NewSPNEGOMechanism(client, spn)
		offered := initMechanism(mechanism)
		kerr := &messages.KRBError{STime: issued, ErrorCode: code, Realm: offered.Ticket.Realm, SName: offered.Ticket.SName}
		encoded, err := kerr.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		token, err := gssapi.WrapToken(gssapi.TokIDError, encoded)
		if err != nil {
			t.Fatal(err)
		}
		if err := mechanism.AcceptResponseToken(token); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("KRB-ERROR %d", code)) {
			t.Fatalf("expected the ticket rejection %d, got %v", code, err)
		}
		retry := initSession(spn)
		if bytes.Equal(retry.TicketRaw, offered.TicketRaw) {
			t.Errorf("ticket rejected with code %d was reused", code)
		}
		_ = mechanism.AcceptResponseToken(token)
		if !bytes.Equal(initSession(spn).TicketRaw, retry.TicketRaw) {
			t.Errorf("late rejection %d discarded a newer ticket", code)
		}
	}
	for _, target := range []string{"cifs/postdated.corp.local", "cifs/invalid.corp.local"} {
		first := initSession(target)
		second := initSession(target)
		if bytes.Equal(first.TicketRaw, second.TicketRaw) {
			t.Errorf("new session reused a ticket outside its validity window for %s", target)
		}
	}

	client.clockOffset += 2 * time.Hour
	refreshed := initSession(spn)
	if bytes.Equal(first.TicketRaw, refreshed.TicketRaw) {
		t.Error("new session reused an expired service ticket")
	}
	client.clockOffset -= 2 * time.Hour

	cached := initSession(spn)
	if err := client.processASRep(asReply, etype, salt, nil, nonce); err != nil {
		t.Fatal(err)
	}
	current := initSession(spn)
	if bytes.Equal(cached.TicketRaw, current.TicketRaw) {
		t.Error("a new credential exchange reused the previous session ticket")
	}
	stored, err := client.ExportTGTCCache()
	if err != nil {
		t.Fatal(err)
	}
	if err := client.LoadTGTFromCCache(stored); err != nil {
		t.Fatal(err)
	}
	imported := initSession(spn)
	if bytes.Equal(current.TicketRaw, imported.TicketRaw) || bytes.Equal(imported.TicketRaw, initSession(spn).TicketRaw) {
		t.Error("an imported TGT reused a credential-session ticket")
	}
	if err := client.processASRep(asReply, etype, salt, nil, nonce); err != nil {
		t.Fatal(err)
	}
	initSession(spn)
	client.PreferRC4ServiceTicket()
	if got := initSession(spn).Ticket.EncPart.EType; got != messages.ETypeRC4HMAC {
		t.Errorf("changing the service-ticket preference left enctype %d cached", got)
	}
}

func startSessionTicketTestKDC(t *testing.T, issued time.Time, tgtKey, serviceKey []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		<-stopped
	})
	go func() {
		defer close(stopped)
		for exchange := 0; ; exchange++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if err := answerSessionTicketTestKDC(conn, issued, tgtKey, serviceKey, exchange); err != nil {
				t.Errorf("test ticket exchange: %v", err)
			}
		}
	}()
	return ln.Addr().String()
}

func answerSessionTicketTestKDC(conn net.Conn, issued time.Time, tgtKey, serviceKey []byte, exchange int) error {
	defer conn.Close()
	const etype = messages.ETypeAES256CTSHMACSHA196
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	raw, err := readTCPFramed(conn)
	if err != nil {
		return err
	}
	var req messages.TGSReq
	if _, err := req.Unmarshal(raw); err != nil {
		return err
	}
	data := messages.EncTGSRepPart{
		Key:   messages.EncryptionKey{KeyType: etype, KeyValue: serviceKey},
		Nonce: req.ReqBody.Nonce, Flags: messages.NewKerberosFlags(messages.TicketFlagForwardable),
		AuthTime: issued, EndTime: issued.Add(time.Hour), SRealm: req.ReqBody.Realm, SName: req.ReqBody.SName,
	}
	if req.ReqBody.EType[0] == messages.ETypeRC4HMAC {
		data.Key = messages.EncryptionKey{KeyType: messages.ETypeRC4HMAC, KeyValue: serviceKey[:16]}
	}
	switch req.ReqBody.SName.NameString[1] {
	case "postdated.corp.local":
		data.StartTime = issued.Add(30 * time.Minute)
	case "invalid.corp.local":
		data.Flags = messages.NewKerberosFlags(messages.TicketFlagInvalid)
	}
	body, err := data.Marshal()
	if err != nil {
		return err
	}
	cipher, err := kerbcrypto.Encrypt(etype, tgtKey, kerbcrypto.KeyUsageTGSRepEncSessionKey, body)
	if err != nil {
		return err
	}
	response := messages.TGSRep{
		CRealm: req.ReqBody.Realm,
		CName:  messages.PrincipalName{NameType: messages.NameTypePrincipal, NameString: []string{"alice"}},
		Ticket: messages.Ticket{
			TktVno: messages.KerberosV5, Realm: req.ReqBody.Realm, SName: req.ReqBody.SName,
			EncPart: messages.EncryptedData{EType: data.Key.KeyType, Cipher: []byte(fmt.Sprintf("fixture-ticket-%d", exchange))},
		},
		EncPart: messages.EncryptedData{EType: etype, Cipher: cipher},
	}
	wire, err := response.Marshal()
	if err != nil {
		return err
	}
	return writeTCPFramed(conn, wire)
}
