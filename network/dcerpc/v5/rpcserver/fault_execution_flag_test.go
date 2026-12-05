package rpcserver

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

func TestRequestFaultReportsExecutionState(t *testing.T) {
	const wholeCall = pdu.PFCFirstFrag | pdu.PFCLastFrag
	for _, tc := range []struct {
		name      string
		request   func(*testing.T) []byte
		auth      *authState
		status    uint32
		wantFlags byte
	}{
		{
			name:      "unknown opnum",
			request:   func(t *testing.T) []byte { return callRequest(t, 2, 0xffff, nil) },
			status:    pdu.NCASOpRngError,
			wantFlags: 0x23,
		},
		{
			name: "unbound context",
			request: func(t *testing.T) []byte {
				return fragment(t, wholeCall, 2, 1, 0, "")
			},
			status:    pdu.NCASFaultContextMismatch,
			wantFlags: 0x23,
		},
		{
			name: "unbound fragmented call",
			request: func(t *testing.T) []byte {
				return fragment(t, pdu.PFCFirstFrag, 2, 1, 0, "")
			},
			status:    pdu.NCASFaultContextMismatch,
			wantFlags: 0x23,
		},
		{
			name: "unmatched continuation",
			request: func(t *testing.T) []byte {
				return fragment(t, pdu.PFCLastFrag, 2, 0, 0, "")
			},
			status:    pdu.NCASProtoError,
			wantFlags: 0x23,
		},
		{
			name: "truncated request body",
			request: func(t *testing.T) []byte {
				request := callRequest(t, 2, 0, nil)[:pdu.HeaderSize]
				binary.LittleEndian.PutUint16(request[8:10], pdu.HeaderSize)
				return request
			},
			status:    pdu.NCASProtoError,
			wantFlags: 0x23,
		},
		{
			name:      "authentication incomplete",
			request:   func(t *testing.T) []byte { return callRequest(t, 2, 0, nil) },
			auth:      &authState{},
			status:    pdu.NCASFaultAccessDenied,
			wantFlags: 0x23,
		},
		{
			name:      "missing packet verifier",
			request:   func(t *testing.T) []byte { return callRequest(t, 2, 0, nil) },
			auth:      &authState{authLevel: pdu.AuthLevelPktIntegrity, established: true},
			status:    pdu.NCASFaultAccessDenied,
			wantFlags: 0x23,
		},
		{
			name: "invalid connect verifier",
			request: func(t *testing.T) []byte {
				return withInvalidConnectVerifier(callRequest(t, 2, 0, nil))
			},
			auth:      &authState{authType: pdu.AuthTypeNTLMSSP, authLevel: pdu.AuthLevelConnect, contextID: 1, established: true},
			status:    pdu.NCASFaultAccessDenied,
			wantFlags: 0x23,
		},
		{
			name:      "stub decode failure",
			request:   func(t *testing.T) []byte { return callRequest(t, 2, 1, nil) },
			status:    pdu.NCASFaultNDR,
			wantFlags: 0x03,
		},
		{
			name:      "uncertain application failure",
			request:   func(t *testing.T) []byte { return callRequest(t, 2, 2, nil) },
			status:    pdu.NCASProtoError,
			wantFlags: 0x03,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			association := boundAssociation(t, &stubService{})
			association.auth = tc.auth
			reply, err := association.Handle(tc.request(t))
			if err != nil {
				t.Fatal(err)
			}
			var fault pdu.Fault
			if _, err := fault.Unmarshal(reply); err != nil {
				t.Fatal(err)
			}
			if fault.Status != tc.status {
				t.Errorf("fault status = %#08x, want %#08x", fault.Status, tc.status)
			}
			if got := reply[3]; got != tc.wantFlags {
				t.Errorf("fault wire flags = %#02x, want %#02x", got, tc.wantFlags)
			}
		})
	}
}

func withInvalidConnectVerifier(request []byte) []byte {
	trailer := pdu.SecTrailer{AuthType: pdu.AuthTypeNTLMSSP, AuthLevel: pdu.AuthLevelConnect, AuthContextID: 2}
	request = append(request, trailer.Marshal()...)
	request = append(request, 0)
	binary.LittleEndian.PutUint16(request[8:10], uint16(len(request)))
	binary.LittleEndian.PutUint16(request[10:12], 1)
	return request
}

func TestTerminalRequestFaultClearsOnlyMatchingPartialCall(t *testing.T) {
	for _, tc := range []struct {
		name        string
		faultedCall uint32
		authFailure bool
		wantCalls   int
		wantType    pdu.PacketType
	}{
		{"same call cannot resume after decode failure", 2, false, 0, pdu.PacketTypeFault},
		{"same call cannot resume after verifier failure", 2, true, 0, pdu.PacketTypeFault},
		{"unrelated call can resume", 3, false, 1, pdu.PacketTypeResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stubService{answer: []byte("response")}
			association := boundAssociation(t, service)
			if tc.authFailure {
				association.auth = &authState{authType: pdu.AuthTypeNTLMSSP, authLevel: pdu.AuthLevelConnect, contextID: 1, established: true}
			}
			if reply, err := association.Handle(fragment(t, pdu.PFCFirstFrag, 2, 0, 0, "part one")); err != nil || len(reply) != 0 {
				t.Fatalf("first fragment returned %x, %v", reply, err)
			}

			malformedFinal := fragment(t, pdu.PFCLastFrag, tc.faultedCall, 0, 0, "")
			wantStatus := uint32(pdu.NCASProtoError)
			if tc.authFailure {
				malformedFinal = withInvalidConnectVerifier(malformedFinal)
				wantStatus = pdu.NCASFaultAccessDenied
			} else {
				malformedFinal = malformedFinal[:pdu.HeaderSize]
				binary.LittleEndian.PutUint16(malformedFinal[8:10], pdu.HeaderSize)
			}
			reply, err := association.Handle(malformedFinal)
			if err != nil {
				t.Fatal(err)
			}
			var fault pdu.Fault
			if _, err := fault.Unmarshal(reply); err != nil || fault.Status != wantStatus {
				t.Fatalf("rejected fragment returned %x, %v", reply, err)
			}

			reply, err = association.Handle(fragment(t, pdu.PFCLastFrag, 2, 0, 0, "part two"))
			if err != nil {
				t.Fatal(err)
			}
			header, err := pdu.PeekHeader(reply)
			if err != nil {
				t.Fatal(err)
			}
			if header.PacketType != tc.wantType || service.callCount() != tc.wantCalls {
				t.Errorf("final fragment returned %v with %d service calls, want %v with %d",
					header.PacketType, service.callCount(), tc.wantType, tc.wantCalls)
			}
		})
	}
}
