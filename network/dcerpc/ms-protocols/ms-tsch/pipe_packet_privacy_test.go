package ms_tsch

import (
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport"
	"github.com/TheManticoreProject/Manticore/windows/credentials"
)

type privacyTestPipeDialer struct {
	transport *fakeTransport
	pipe      string
}

func (d *privacyTestPipeDialer) RPCTransport(pipe string) (transport.Transport, error) {
	d.pipe = pipe
	return d.transport, nil
}

func TestTaskSchedulerPipeRequiresConfiguredPacketPrivacy(t *testing.T) {
	creds, err := credentials.NewCredentials("LAB", "alice", "fixture-password", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []bool{false, true} {
		name := "ambient SMB authentication"
		if required {
			name = "required RPC packet privacy"
		}
		t.Run(name, func(t *testing.T) {
			wire := &fakeTransport{}
			wire.queue(bindAck(t)) // A peer that offered no RPC authentication.
			dialer := &privacyTestPipeDialer{transport: wire}
			scheduler := New(dialer)
			defer scheduler.Close()

			config, canConfigure := any(scheduler).(interface {
				SetPacketPrivacy(*credentials.Credentials) error
			})
			if required {
				// Compare the BIND bytes on the previous release as well as a
				// release that exposes the configuration method.
				if canConfigure {
					if err := config.SetPacketPrivacy(creds); err != nil {
						t.Fatal(err)
					}
					if err := config.SetPacketPrivacy(nil); err == nil {
						t.Fatal("nil credentials canceled the packet privacy requirement")
					}
				}
			}
			connectErr := scheduler.Connect()
			if dialer.pipe != pipeName || len(wire.sent) != 1 {
				t.Fatalf("bound pipe %q, sent %d PDUs", dialer.pipe, len(wire.sent))
			}
			var bind pdu.Bind
			if _, err := bind.Unmarshal(wire.sent[0]); err != nil {
				t.Fatal(err)
			}
			if required {
				trailer, token, err := pdu.ExtractAuthVerifier(wire.sent[0])
				if err != nil {
					t.Fatal(err)
				}
				if trailer == nil || trailer.AuthType != pdu.AuthTypeNTLMSSP ||
					trailer.AuthLevel != pdu.AuthLevelPktPrivacy || len(token) == 0 {
					t.Fatalf("BIND auth trailer %+v, token length %d, want NTLM packet privacy", trailer, len(token))
				}
				if connectErr == nil || scheduler.IsConnected() {
					t.Fatal("required packet privacy accepted an unprotected bind acknowledgement")
				}
			} else if bind.Header.AuthLength != 0 || connectErr != nil || !scheduler.IsConnected() {
				t.Fatalf("ambient bind auth length %d, err=%v, connected=%v",
					bind.Header.AuthLength, connectErr, scheduler.IsConnected())
			} else if canConfigure && config.SetPacketPrivacy(creds) == nil {
				t.Fatal("packet privacy configuration accepted after Connect")
			}
		})
	}
}
