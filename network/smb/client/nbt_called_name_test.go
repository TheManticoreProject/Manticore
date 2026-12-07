package client

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/netbios"
	"github.com/TheManticoreProject/Manticore/network/netbios/nbns"
	"github.com/TheManticoreProject/Manticore/network/smb"
	smb1commands "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	smb2dialects "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	smb2msg "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	smb2commands "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	smb2flags "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
)

func TestNetBIOSDialUsesCalledHostNameBeforeWildcard(t *testing.T) {
	smb1Reply := smb1TreeHostnameTestReply(t, smb1commands.NewNegotiateResponse())
	smb2Response := smb2commands.NewNegotiateResponse()
	smb2Response.DialectRevision = smb2dialects.SMB2_DIALECT_2_1_0
	smb2Response.MaxTransactSize, smb2Response.MaxReadSize, smb2Response.MaxWriteSize = 65536, 65536, 65536
	smb2Message := smb2msg.NewMessage()
	smb2Message.Header.AddFlags(smb2flags.SMB2_FLAGS_SERVER_TO_REDIR)
	smb2Message.Header.Credit = 1
	smb2Message.SetCommand(smb2Response)
	smb2Reply, err := smb2Message.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		host    string
		policy  NegotiationPolicy
		dialect smb.SMBProtocolVersion
		refusal byte
		want    []string
	}{
		{"SMB1 short host", "FileSrv", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0, []string{"FILESRV"}},
		{"SMB2 short host", "FileSrv", PolicyStrictOrder, smb.SMB_VERSION_2_1, 0, []string{"FILESRV"}},
		{"multi-protocol DNS name", "FileSrv.example.test.", PolicyHighestInSet, smb.SMB_VERSION_1_0, 0, []string{"FILESRV"}},
		{"called alias not present", "alias.example.test", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0x82, []string{"ALIAS", "*SMBSERVER"}},
		{"not listening on alias", "alias", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0x80, []string{"ALIAS", "*SMBSERVER"}},
		{"calling name refused", "FileSrv", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0x81, []string{"FILESRV"}},
		{"literal IP", "127.0.0.1", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0, []string{"*SMBSERVER"}},
		{"mapped literal IP", "::ffff:127.0.0.1", PolicyHighestInSet, smb.SMB_VERSION_1_0, 0, []string{"*SMBSERVER"}},
		{"label too long", "server-name-overflow.example.test", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0, []string{"*SMBSERVER"}},
		{"non-ASCII label", "ſerver.example.test", PolicyStrictOrder, smb.SMB_VERSION_1_0, 0, []string{"*SMBSERVER"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ln.SetDeadline(time.Now().Add(2 * time.Second))
			type capture struct {
				names []string
				err   error
			}
			done := make(chan capture, 1)
			reply := smb1Reply
			if tc.dialect == smb.SMB_VERSION_2_1 {
				reply = smb2Reply
			}
			go func() {
				names, err := serveNBTCalledNameNegotiation(ln, reply, tc.refusal)
				done <- capture{names, err}
			}()

			addr := ln.Addr().(*net.TCPAddr)
			dial := dialStrictOrder
			if tc.policy == PolicyHighestInSet {
				dial = dialHighestInSet
			}
			c, err := dial(tc.host, addr.IP, addr.Port, Options{
				Transport: TransportNetBIOS, Workstation: "LABCLIENT", DialTimeout: time.Second,
			}, []smb.SMBProtocolVersion{tc.dialect})
			if c != nil {
				defer c.Disconnect()
			}
			observed := <-done
			var wantErr error
			if tc.refusal == 0x81 {
				wantErr = netbios.NEGATIVE_SESSION_NOT_LISTENING_FOR_CALLING_NAME
			}
			if observed.err != nil || !errors.Is(err, wantErr) {
				t.Fatalf("NetBIOS negotiate: client error %v, server error %v, called names %v", err, observed.err, observed.names)
			}
			if !slices.Equal(observed.names, tc.want) {
				t.Errorf("CALLED names = %q, want %q", observed.names, tc.want)
			}
		})
	}
}

func serveNBTCalledNameNegotiation(ln *net.TCPListener, reply []byte, refusal byte) ([]string, error) {
	var names []string
	for {
		conn, err := ln.AcceptTCP()
		if err != nil {
			return names, err
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
			return names, err
		}
		typ, body, err := nbtReadFrame(conn)
		if err != nil {
			return names, err
		}
		called, suffix, consumed, err := nbns.DecodeSessionServiceName(body)
		if err != nil || typ != 0x81 || suffix != 0x20 {
			return names, fmt.Errorf("invalid SESSION REQUEST: type %#x, called %q<%02x>, %v", typ, called, suffix, err)
		}
		calling, suffix, _, err := nbns.DecodeSessionServiceName(body[consumed:])
		if err != nil || calling != "LABCLIENT" || suffix != 0 {
			return names, fmt.Errorf("invalid CALLING name %q<%02x>, %v", calling, suffix, err)
		}
		names = append(names, called)
		if refusal != 0 && called != "*SMBSERVER" {
			if _, err := conn.Write([]byte{0x83, 0, 0, 1, refusal}); err != nil {
				return names, err
			}
			if refusal == 0x81 {
				return names, nil
			}
			conn.Close()
			refusal = 0
			continue
		}
		if _, err := conn.Write([]byte{0x82, 0, 0, 0}); err != nil {
			return names, err
		}
		if _, _, err := nbtReadFrame(conn); err != nil {
			return names, err
		}
		return names, writeDirectTCPFrame(conn, reply)
	}
}
