package client

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	smb1msg "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	smb1commands "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/command_interface"
	smb1flags "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
)

func TestSMB1TreeConnectPreservesDialHostname(t *testing.T) {
	dialIP := net.IPv4(127, 0, 0, 1)
	for _, test := range []struct {
		name      string
		dial      func(string, net.IP, int, Options, []smb.SMBProtocolVersion) (*Client, error)
		host      string
		unicode   bool
		retarget  net.IP
		reconnect bool
		wantHost  string
	}{
		{name: "strict Unicode", dial: dialStrictOrder, host: "LabAlias", unicode: true, wantHost: "LabAlias"},
		{name: "handoff OEM", dial: dialHighestInSet, host: "LabAlias", wantHost: "LabAlias"},
		{name: "strict literal IP", dial: dialStrictOrder, host: "::ffff:127.0.0.1", unicode: true, wantHost: "127.0.0.1"},
		{name: "handoff literal IP", dial: dialHighestInSet, host: "::ffff:127.0.0.1", wantHost: "127.0.0.1"},
		{name: "changed host IP", dial: dialStrictOrder, host: "LabAlias", retarget: net.IPv4(192, 0, 2, 20), wantHost: "192.0.2.20"},
		{name: "reconnect changes host IP", dial: dialStrictOrder, host: "LabAlias", retarget: net.IPv4(192, 0, 2, 20), reconnect: true, wantHost: "192.0.2.20"},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: dialIP})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			negotiate := smb1commands.NewNegotiateResponse()
			if test.unicode {
				negotiate.Capabilities |= capabilities.CAP_UNICODE
			}
			negotiateReply := smb1TreeHostnameTestReply(t, negotiate)
			treeReply := smb1TreeHostnameTestReply(t, smb1commands.NewTreeConnectAndxResponse())
			type capturedTree struct {
				request []byte
				err     error
			}
			seen := make(chan capturedTree, 1)
			go func() {
				raw, err := captureSMB1TreeRequest(listener, negotiateReply, treeReply)
				seen <- capturedTree{raw, err}
			}()

			port := listener.Addr().(*net.TCPAddr).Port
			prefs := []smb.SMBProtocolVersion{smb.SMB_VERSION_1_0, smb.SMB_VERSION_2_0_2}
			c, err := test.dial(test.host, dialIP, port, Options{DialTimeout: time.Second}, prefs)
			if err != nil {
				t.Fatalf("dial SMB1: %v", err)
			}
			defer c.Disconnect()
			engine := c.backend.(*smb1Backend).engine
			var newTransport *replayTransport
			if test.reconnect {
				// Reconnect to a different address using a scripted peer so
				// the test can use a reserved IP without contacting it.
				engine.Transport.Close()
				newTransport = &replayTransport{responses: [][]byte{negotiateReply, treeReply}}
				engine.Transport = newTransport
				if err := engine.Connect(test.retarget, port); err != nil {
					t.Fatalf("reconnect SMB1: %v", err)
				}
			} else if test.retarget != nil {
				engine.SetHost(test.retarget)
			}
			engine.Session = &smb1.Session{SessionUID: 1}
			if err := c.TreeConnect("files"); err != nil {
				t.Fatalf("TreeConnect: %v", err)
			}

			var raw []byte
			if newTransport != nil {
				raw = newTransport.sent[1] // NEGOTIATE, then TREE_CONNECT_ANDX
			} else {
				capture := <-seen
				if capture.err != nil {
					t.Fatal(capture.err)
				}
				raw = capture.request
			}
			msg := smb1msg.NewMessage()
			if err := msg.Unmarshal(raw); err != nil {
				t.Fatalf("unmarshal tree connect: %v", err)
			}
			request, ok := msg.Command.(*smb1commands.TreeConnectAndxRequest)
			if !ok {
				t.Fatalf("command = %T, want *TreeConnectAndxRequest", msg.Command)
			}
			wantPath := "\\\\" + test.wantHost + "\\files"
			want := []byte(wantPath + "\x00")
			if test.unicode {
				want = append(utf16.EncodeUTF16LE(wantPath), 0, 0)
			}
			if !bytes.Equal(request.Path, want) {
				t.Errorf("wire UNC = %q, want %q", request.Path, want)
			}
		})
	}
}

func smb1TreeHostnameTestReply(t *testing.T, command command_interface.CommandInterface) []byte {
	t.Helper()
	msg := smb1msg.NewMessage()
	msg.Header.SetFlags(smb1flags.FLAGS_REPLY)
	msg.AddCommand(command)
	raw, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func captureSMB1TreeRequest(listener *net.TCPListener, negotiateReply, treeReply []byte) ([]byte, error) {
	conn, err := listener.AcceptTCP()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, err
	}
	if _, err := readDirectTCPFrame(conn); err != nil {
		return nil, err
	}
	if err := writeDirectTCPFrame(conn, negotiateReply); err != nil {
		return nil, err
	}
	request, err := readDirectTCPFrame(conn)
	if err != nil {
		return nil, err
	}
	return request, writeDirectTCPFrame(conn, treeReply)
}
