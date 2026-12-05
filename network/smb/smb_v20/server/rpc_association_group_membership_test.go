package server_test

import (
	"net"
	"testing"

	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	smb2pipe "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport/smb2"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

func TestRPCGroupMembershipOverSMB2(t *testing.T) {
	_, port := startServer(t, server.Config{RequireSigning: true})
	connect := func(guid [16]byte, dialect dialects.Dialect) *client.Client {
		ip := net.ParseIP("127.0.0.1")
		c := client.NewClientUsingTCPTransport(ip, port)
		c.ClientGuid = guid
		c.Profile = c.Profile.Clone()
		c.Profile.Dialects = []dialects.Dialect{dialect}
		if err := c.Connect(ip, port); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Disconnect() })
		creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SessionSetup(creds); err != nil {
			t.Fatal(err)
		}
		if err := c.TreeConnect("IPC$"); err != nil {
			t.Fatal(err)
		}
		return c
	}

	machine := [16]byte{1}
	smb3 := dialects.SMB2_DIALECT_3_1_1
	first, group := smb2BindGroup(t, connect(machine, smb3), 0)
	if group == 0 {
		t.Fatal("new group was rejected")
	}
	second, joined := smb2BindGroup(t, connect(machine, smb3), group)
	if joined != group {
		t.Errorf("same machine joined group %#x, want %#x", joined, group)
	}
	if _, got := smb2BindGroup(t, connect([16]byte{2}, smb3), group); got != 0 {
		t.Errorf("different machine joined group %#x", got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if _, got := smb2BindGroup(t, connect(machine, smb3), group); got != 0 {
		t.Errorf("machine joined retired group %#x", got)
	}

	tests := []struct {
		name    string
		guid    [16]byte
		dialect dialects.Dialect
	}{
		{"zero GUID", [16]byte{}, smb3},
		{"SMB 2.0.2 ignores GUID", machine, dialects.SMB2_DIALECT_2_0_2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			singleSession := connect(test.guid, test.dialect)
			_, sessionGroup := smb2BindGroup(t, singleSession, 0)
			if _, got := smb2BindGroup(t, singleSession, sessionGroup); sessionGroup == 0 || got != sessionGroup {
				t.Errorf("same SMB session joined group %#x, want %#x", got, sessionGroup)
			}
			if _, got := smb2BindGroup(t, connect(test.guid, test.dialect), sessionGroup); got != 0 {
				t.Errorf("a different session without a machine identity joined group %#x", got)
			}
		})
	}
}

func smb2BindGroup(t *testing.T, c *client.Client, requested uint32) (*smb2pipe.SMBNamedPipe, uint32) {
	t.Helper()
	pipe := smb2pipe.New(c, srvsvc.PipeName)
	if err := pipe.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pipe.Close() })
	bind := pdu.Bind{
		Header:       pdu.NewHeader(pdu.PacketTypeBind, pdu.PFCFirstFrag|pdu.PFCLastFrag, 1),
		MaxXmitFrag:  4280,
		MaxRecvFrag:  4280,
		AssocGroupID: requested,
		ContextList: []pdu.ContextElement{{
			AbstractSyntax:   srvsvc.SyntaxID(),
			TransferSyntaxes: []syntax.SyntaxID{syntax.NDRTransferSyntax()},
		}},
	}
	wire, err := bind.Marshal()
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
		return pipe, 0
	}
	var ack pdu.BindAck
	if _, err := ack.Unmarshal(reply); err != nil {
		t.Fatal(err)
	}
	if len(ack.Results) != 1 || ack.Results[0].Result != pdu.ResultAcceptance {
		t.Fatalf("bind context rejected: %#v", ack.Results)
	}
	return pipe, ack.AssocGroupID
}
