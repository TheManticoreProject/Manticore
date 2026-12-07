package rpcserver

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

func TestAssociationGroupMembership(t *testing.T) {
	dispatcher := New(&stubService{})
	first := openGroupPeer(dispatcher, "client-one")
	group := bindGroup(t, first, 0)
	if group == 0 {
		t.Fatal("bind returned zero group")
	}
	second := openGroupPeer(dispatcher, "client-one")
	if other := bindGroup(t, second, 0); other == group {
		t.Errorf("two new groups received the same ID %#x", group)
	}
	defer closeGroupPeer(t, second)

	joined := openGroupPeer(dispatcher, "client-one")
	if got := bindGroup(t, joined, group); got != group {
		t.Fatalf("same peer joined group %#x, want %#x", got, group)
	}
	rejectGroup(t, openGroupPeer(dispatcher, "client-two"), group)
	rejectGroup(t, openGroupPeer(dispatcher, ""), group)
	rejectGroup(t, openGroupPeer(dispatcher, "client-one"), 0xffffffff)
	otherEndpoint := New(&stubService{})
	otherConnection := openGroupPeer(otherEndpoint, "client-one")
	if otherGroup := bindGroup(t, otherConnection, 0); otherGroup == group {
		t.Errorf("two endpoints received the same group ID %#x", group)
	}
	defer closeGroupPeer(t, otherConnection)
	rejectGroup(t, openGroupPeer(otherEndpoint, "client-one"), group)

	closeGroupPeer(t, first)
	last := openGroupPeer(dispatcher, "client-one")
	if got := bindGroup(t, last, group); got != group {
		t.Fatalf("group with another live connection returned %#x, want %#x", got, group)
	}
	closeGroupPeer(t, joined)
	closeGroupPeer(t, last)
	rejectGroup(t, openGroupPeer(dispatcher, "client-one"), group)

	// A repeated bind stays in the same group, even when the offer is zero.
	other := bindGroup(t, second, 0)
	if repeat := bindGroup(t, second, 0); repeat != other {
		t.Errorf("repeated bind changed group %#x to %#x", other, repeat)
	}
}

func TestConnectionCannotSwitchAssociationGroups(t *testing.T) {
	dispatcher := New(&stubService{})
	first := openGroupPeer(dispatcher, "client")
	defer closeGroupPeer(t, first)
	second := openGroupPeer(dispatcher, "client")
	defer closeGroupPeer(t, second)
	firstGroup := bindGroup(t, first, 0)
	secondGroup := bindGroup(t, second, 0)
	if firstGroup == secondGroup {
		t.Fatalf("expected two distinct groups, got %#x", firstGroup)
	}
	rejectGroup(t, first, secondGroup)
	if repeat := bindGroup(t, first, firstGroup); repeat != firstGroup {
		t.Errorf("connection no longer belongs to group %#x, got %#x", firstGroup, repeat)
	}
}

func groupBindReply(t *testing.T, association *Association, group uint32) []byte {
	t.Helper()
	wire := bindRequest(t, 1, 4280, testSyntax())
	binary.LittleEndian.PutUint32(wire[pdu.HeaderSize+4:], group)
	reply, err := association.Handle(wire)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func bindGroup(t *testing.T, association *Association, requested uint32) uint32 {
	t.Helper()
	reply := groupBindReply(t, association, requested)
	var ack pdu.BindAck
	if _, err := ack.Unmarshal(reply); err != nil {
		t.Fatalf("bind for group %#x: %v", requested, err)
	}
	return ack.AssocGroupID
}

func rejectGroup(t *testing.T, association *Association, requested uint32) {
	t.Helper()
	reply := groupBindReply(t, association, requested)
	var nak pdu.BindNak
	if _, err := nak.Unmarshal(reply); err != nil {
		t.Errorf("bind for group %#x was accepted: %x", requested, reply)
	}
}

// Use the original entry point on revisions without a peer-aware dispatcher so
// the same wire assertions run against the pre-fix server.
func openGroupPeer(dispatcher *Dispatcher, peer string) *Association {
	if opener, ok := any(dispatcher).(interface {
		OpenWithPeer(string, string) *Association
	}); ok {
		return opener.OpenWithPeer(`\PIPE\srvsvc`, peer)
	}
	return dispatcher.OpenWithEndpoint(`\PIPE\srvsvc`)
}

func closeGroupPeer(t *testing.T, association *Association) {
	t.Helper()
	if closer, ok := any(association).(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
