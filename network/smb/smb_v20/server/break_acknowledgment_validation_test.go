package server_test

import (
	"bytes"
	"net"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/command_interface"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

func checkBreakAcknowledgment(t *testing.T, c *client.Client, label string, command command_interface.CommandInterface, want nt_status.NT_STATUS) {
	t.Helper()
	request := c.NewRequest(command)
	asyncLockSend(t, c, request)
	replies := asyncLockReadFrame(t, c)
	if len(replies) != 1 {
		t.Fatalf("%s: expected one SMB2 reply, got %d", label, len(replies))
	}
	reply := replies[0]
	if reply.header.Command != codes.SMB2_OPLOCK_BREAK || reply.header.MessageId != request.Header.MessageId ||
		reply.header.SessionId != request.Header.SessionId || !reply.header.Flags.IsSigned() ||
		!bytes.Equal(reply.body, []byte{9, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("%s: unexpected SMB2 error response %+v with body %x", label, reply.header, reply.body)
	}
	if got := nt_status.NT_STATUS(reply.header.Status); got != want {
		t.Errorf("%s: got %s, want %s", label, got, want)
	}
}

func TestUnsolicitedClassicOplockAcknowledgment(t *testing.T) {
	_, a, b := byteRangeTestConnections(t)
	owner := byteRangeOpen(t, a, "sample.txt", fileflags.FILE_READ_DATA)
	id := rangeCachingOplock(t, b, "sample.txt", commands.SMB2_OPLOCK_LEVEL_II)
	ack := commands.NewOplockBreakRequest()
	ack.FileId = id
	checkBreakAcknowledgment(t, b, "level II held without break", ack, nt_status.NT_STATUS_INVALID_DEVICE_STATE)
	checkBreakAcknowledgment(t, a, "another connection's open", ack, nt_status.NT_STATUS_FILE_CLOSED)
	ack.FileId.Persistent++
	checkBreakAcknowledgment(t, b, "wrong persistent FileId", ack, nt_status.NT_STATUS_FILE_CLOSED)
	ack.FileId = id
	if err := a.Lock(owner, 5, 1, true, true); err != nil {
		t.Fatal(err)
	}
	assertRangeOplockBreak(t, b, id)
	checkBreakAcknowledgment(t, b, "no-ACK break on open", ack, nt_status.NT_STATUS_INVALID_DEVICE_STATE)
	if err := b.CloseFile(id); err != nil {
		t.Fatal(err)
	}
	checkBreakAcknowledgment(t, b, "closed open", ack, nt_status.NT_STATUS_FILE_CLOSED)
	ack.FileId = owner
	checkBreakAcknowledgment(t, a, "open without an oplock", ack, nt_status.NT_STATUS_INVALID_DEVICE_STATE)
}

func TestUnsolicitedLeaseAcknowledgment(t *testing.T) {
	_, port := startServer(t, server.Config{RequireSigning: true})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	if a.ClientGuid != peer.ClientGuid {
		t.Fatal("fixture requires a second connection from the same client")
	}
	ip := net.IPv4(127, 0, 0, 1)
	other := client.NewClientUsingTCPTransport(ip, port)
	t.Cleanup(func() { other.Disconnect() })
	other.ClientGuid = a.ClientGuid
	other.ClientGuid[0] ^= 0x80
	if err := other.Connect(ip, port); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SessionSetup(creds); err != nil {
		t.Fatal(err)
	}
	if err := other.TreeConnect("files"); err != nil {
		t.Fatal(err)
	}

	ack := commands.NewLeaseBreakAckRequest()
	ack.LeaseKey = [16]byte{0xa5}
	checkBreakAcknowledgment(t, a, "unknown lease key", ack, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND)
	id, _ := rangeCachingLease(t, a, "hello.txt", ack.LeaseKey, 3, createcontext.SMB2_LEASE_READ_CACHING, 4)
	wrongKey := *ack
	wrongKey.LeaseKey[1]++
	checkBreakAcknowledgment(t, a, "different key on a client with a lease", &wrongKey, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND)
	checkBreakAcknowledgment(t, other, "lease from another client GUID", ack, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND)
	checkBreakAcknowledgment(t, peer, "known lease on same client's other connection", ack, nt_status.NT_STATUS_UNSUCCESSFUL)
	owner := byteRangeOpen(t, other, "hello.txt", fileflags.FILE_READ_DATA)
	if err := other.Lock(owner, 5, 1, true, true); err != nil {
		t.Fatal(err)
	}
	if notice, err := a.WaitBreakNotification(); err != nil || notice.LeaseBreak == nil || notice.LeaseBreak.AckRequired() {
		t.Fatalf("fixture expected a lease break without acknowledgment: %+v, %v", notice, err)
	}
	checkBreakAcknowledgment(t, a, "broken lease remains known", ack, nt_status.NT_STATUS_UNSUCCESSFUL)
	denied, _ := rangeCachingLease(t, peer, "hello.txt", ack.LeaseKey, 3, createcontext.SMB2_LEASE_NONE, 5)
	if err := a.CloseFile(id); err != nil {
		t.Fatal(err)
	}
	checkBreakAcknowledgment(t, a, "lease with one remaining NONE open", ack, nt_status.NT_STATUS_UNSUCCESSFUL)
	if err := peer.CloseFile(denied); err != nil {
		t.Fatal(err)
	}
	checkBreakAcknowledgment(t, a, "lease after last close", ack, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND)
}

type invalidBreakAcknowledgment struct{ *commands.OplockBreakRequest }

func (ack invalidBreakAcknowledgment) Marshal() ([]byte, error) {
	body, err := ack.OplockBreakRequest.Marshal()
	if err == nil {
		body[0]++
	}
	return body, err
}

func TestBreakAcknowledgmentStructureAndLegacyDialect(t *testing.T) {
	_, port := startServer(t, server.Config{RequireSigning: true})
	a, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	older, err := dial(t, port, dialects.SMB2_DIALECT_2_0_2, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	classic := commands.NewOplockBreakRequest()
	classic.FileId = byteRangeOpen(t, a, "hello.txt", fileflags.FILE_READ_DATA)
	checkBreakAcknowledgment(t, a, "invalid structure size", invalidBreakAcknowledgment{classic}, nt_status.NT_STATUS_INVALID_PARAMETER)
	id := byteRangeOpen(t, older, "hello.txt", fileflags.FILE_READ_DATA)
	idBytes, err := id.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ack := commands.NewLeaseBreakAckRequest()
	copy(ack.LeaseKey[:], idBytes)
	checkBreakAcknowledgment(t, older, "36-byte command uses classic FileId under SMB 2.0.2", ack, nt_status.NT_STATUS_INVALID_DEVICE_STATE)
	ack.LeaseKey[0]++
	checkBreakAcknowledgment(t, older, "legacy 36-byte command with wrong FileId", ack, nt_status.NT_STATUS_FILE_CLOSED)
}
