package rpcserver

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/client"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

type headerSigningTestTransport struct {
	loopTransport
	offer bool
	ack   bool
}

func (l *headerSigningTestTransport) Send(packet []byte) error {
	if len(packet) >= pdu.HeaderSize && pdu.PacketType(packet[2]) == pdu.PacketTypeBind {
		packet = append([]byte(nil), packet...)
		packet[3] &^= byte(pdu.PFCSupportHeaderSign)
		if l.offer {
			packet[3] |= byte(pdu.PFCSupportHeaderSign)
		}
	}
	return l.loopTransport.Send(packet)
}

func (l *headerSigningTestTransport) Recv() ([]byte, error) {
	packet, err := l.loopTransport.Recv()
	if err == nil && len(packet) >= pdu.HeaderSize && pdu.PacketType(packet[2]) == pdu.PacketTypeBindAck {
		l.ack = pdu.PFCFlags(packet[3]).Has(pdu.PFCSupportHeaderSign)
	}
	return packet, err
}

func bindHeaderSigningTestClient(t *testing.T, level uint8, offer bool) (*client.Client, *headerSigningTestTransport, *stubService) {
	t.Helper()
	service := &stubService{answer: []byte("response")}
	wire := &headerSigningTestTransport{
		loopTransport: loopTransport{association: ntlmEndpoint(t, service).Open()},
		offer:         offer,
	}
	rpc := client.NewClient(wire)
	t.Cleanup(func() { _ = rpc.Close() })
	if level != pdu.AuthLevelNone {
		creds, err := credentials.NewCredentials("LAB", "alice", "Passw0rd!", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := rpc.SetAuth(pdu.AuthTypeNTLMSSP, level, creds); err != nil {
			t.Fatal(err)
		}
	}
	if err := rpc.Bind(testSyntax()); err != nil {
		t.Fatal(err)
	}
	return rpc, wire, service
}

func TestRPCServerAcknowledgesEligibleNTLMHeaderSigning(t *testing.T) {
	for _, tc := range []struct {
		name  string
		level uint8
		offer bool
		want  bool
	}{
		{"unauthenticated offer", pdu.AuthLevelNone, true, false},
		{"connect level offer", pdu.AuthLevelConnect, true, false},
		{"packet level offer", pdu.AuthLevelPkt, true, false},
		{"integrity", pdu.AuthLevelPktIntegrity, true, true},
		{"privacy", pdu.AuthLevelPktPrivacy, true, true},
		{"integrity without offer", pdu.AuthLevelPktIntegrity, false, false},
		{"privacy without offer", pdu.AuthLevelPktPrivacy, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc, wire, _ := bindHeaderSigningTestClient(t, tc.level, tc.offer)
			if wire.ack != tc.want || rpc.HeaderSigningSupported() != tc.want {
				t.Errorf("wire acknowledgment = %v, client reports %v, want %v", wire.ack, rpc.HeaderSigningSupported(), tc.want)
			}
			reply, err := rpc.Call(0, []byte("request"))
			if err != nil || string(reply) != "response" {
				t.Fatalf("post-bind call returned %q, %v", reply, err)
			}
		})
	}
}

func TestRPCServerRejectsTamperedNTLMHeadersAndTrailers(t *testing.T) {
	for _, level := range []struct {
		name string
		auth uint8
	}{
		{"integrity", pdu.AuthLevelPktIntegrity},
		{"privacy", pdu.AuthLevelPktPrivacy},
	} {
		t.Run(level.name, func(t *testing.T) {
			t.Run("header", func(t *testing.T) {
				rpc, wire, service := bindHeaderSigningTestClient(t, level.auth, true)
				wire.tamper = func(packet []byte) { packet[5] ^= 1 } // reserved DREP byte
				assertNTLMHeaderTamperRejected(t, rpc, service)
			})
			t.Run("security trailer", func(t *testing.T) {
				rpc, wire, service := bindHeaderSigningTestClient(t, level.auth, true)
				wire.tamper = func(packet []byte) {
					authLength := int(binary.LittleEndian.Uint16(packet[10:12]))
					trailer := len(packet) - authLength - pdu.SecTrailerSize
					packet[trailer+2] ^= 1 // change the padding length
				}
				assertNTLMHeaderTamperRejected(t, rpc, service)
			})
		})
	}
}

func assertNTLMHeaderTamperRejected(t *testing.T, rpc *client.Client, service *stubService) {
	t.Helper()
	_, err := rpc.Call(0, []byte("request"))
	var fault *pdu.Fault
	if !errors.As(err, &fault) || fault.Status != pdu.NCASFaultAccessDenied || service.callCount() != 0 {
		t.Fatalf("tampered call returned %v with %d service calls, want access denied before dispatch",
			err, service.callCount())
	}
}
