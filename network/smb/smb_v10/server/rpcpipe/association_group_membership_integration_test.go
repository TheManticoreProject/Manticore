//go:build integration

package rpcpipe

import (
	"net"
	"testing"

	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	dcerpcsmb "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport/smb"
	smbclient "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestRPCGroupMembershipOverSMB1(t *testing.T) {
	port := startPipeServer(t)
	firstSession := connectGroupTestSMB1(t, port)
	first := newGroupTestPipe(t, firstSession)
	group := exchangeGroupBind(t, first, 0)
	if group == 0 {
		t.Fatal("new group was rejected")
	}
	second := newGroupTestPipe(t, firstSession)
	if joined := exchangeGroupBind(t, second, group); joined != group {
		t.Errorf("another open on the same SMB session joined group %#x, want %#x", joined, group)
	}
	different := newGroupTestPipe(t, connectGroupTestSMB1(t, port))
	if joined := exchangeGroupBind(t, different, group); joined != 0 {
		t.Errorf("another SMB session joined group %#x", joined)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	third := newGroupTestPipe(t, firstSession)
	if joined := exchangeGroupBind(t, third, group); joined != 0 {
		t.Errorf("SMB session joined retired group %#x", joined)
	}
}

func connectGroupTestSMB1(t *testing.T, port int) *smbclient.Client {
	t.Helper()
	ip := net.ParseIP("127.0.0.1")
	client := smbclient.NewClientUsingTCPTransport(ip, port)
	client.Workstation = "WORKSTATION"
	if err := client.Connect(ip, port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Disconnect() })
	creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	if err := client.TreeConnect("IPC$"); err != nil {
		t.Fatal(err)
	}
	return client
}

func newGroupTestPipe(t *testing.T, client *smbclient.Client) *dcerpcsmb.SMBNamedPipe {
	t.Helper()
	pipe := dcerpcsmb.New(client, srvsvc.PipeName)
	if err := pipe.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pipe.Close() })
	return pipe
}

func exchangeGroupBind(t *testing.T, pipe *dcerpcsmb.SMBNamedPipe, group uint32) uint32 {
	t.Helper()
	request := pdu.Bind{
		Header:       pdu.NewHeader(pdu.PacketTypeBind, pdu.PFCFirstFrag|pdu.PFCLastFrag, 1),
		MaxXmitFrag:  4280,
		MaxRecvFrag:  4280,
		AssocGroupID: group,
		ContextList: []pdu.ContextElement{{
			AbstractSyntax:   srvsvc.SyntaxID(),
			TransferSyntaxes: []syntax.SyntaxID{syntax.NDRTransferSyntax()},
		}},
	}
	wire, err := request.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := pipe.Send(wire); err != nil {
		t.Fatal(err)
	}
	reply, err := pipe.Recv()
	if err != nil {
		t.Fatal(err)
	}
	header, err := pdu.PeekHeader(reply)
	if err != nil {
		t.Fatal(err)
	}
	if header.PacketType == pdu.PacketTypeBindNak {
		return 0
	}
	var ack pdu.BindAck
	if _, err := ack.Unmarshal(reply); err != nil {
		t.Fatal(err)
	}
	if len(ack.Results) != 1 || ack.Results[0].Result != pdu.ResultAcceptance {
		t.Fatalf("bind context rejected: %#v", ack.Results)
	}
	return ack.AssocGroupID
}
