package ms_rrp_test

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	rrp "github.com/TheManticoreProject/Manticore/network/dcerpc/ms-protocols/ms-rrp"
	rpctransport "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport"
	rpcsmb2 "github.com/TheManticoreProject/Manticore/network/dcerpc/v5/transport/smb2"
	smb2 "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

type winregSMBPeer struct {
	responses   [][]byte
	commands    []codes.CommandCode
	createTimes []time.Time
	lastID      uint64
}

func (*winregSMBPeer) Connect(net.IP, int) error { return nil }
func (*winregSMBPeer) Close() error              { return nil }
func (*winregSMBPeer) IsConnected() bool         { return true }
func (*winregSMBPeer) SetTimeout(time.Duration)  {}

func (p *winregSMBPeer) Send(raw []byte) (int, error) {
	request := message.NewMessage()
	if _, err := request.Unmarshal(raw); err != nil {
		return 0, err
	}
	p.commands = append(p.commands, request.Header.Command)
	if request.Header.Command == codes.SMB2_CREATE {
		p.createTimes = append(p.createTimes, time.Now())
	}
	p.lastID = uint64(request.Header.MessageId)
	return len(raw), nil
}

func (p *winregSMBPeer) Receive() ([]byte, error) {
	if len(p.responses) == 0 {
		return nil, errors.New("unexpected SMB exchange")
	}
	raw := p.responses[0]
	p.responses = p.responses[1:]
	binary.LittleEndian.PutUint64(raw[24:32], p.lastID)
	return raw, nil
}

type winregSMBDialer struct{ client *smb2.Client }

func (d winregSMBDialer) RPCTransport(pipe string) (rpctransport.Transport, error) {
	return rpcsmb2.New(d.client, pipe), nil
}

func TestWinregRetriesOnlyTransientPipeOpen(t *testing.T) {
	for _, tt := range []struct {
		name        string
		openStatus  []nt_status.NT_STATUS
		wantSuccess bool
	}{
		{"first open succeeds", []nt_status.NT_STATUS{0}, true},
		{"temporary unavailability", []nt_status.NT_STATUS{nt_status.NT_STATUS_PIPE_NOT_AVAILABLE, 0}, true},
		{"access denied", []nt_status.NT_STATUS{nt_status.NT_STATUS_ACCESS_DENIED}, false},
		{"persistent unavailability", []nt_status.NT_STATUS{nt_status.NT_STATUS_PIPE_NOT_AVAILABLE, nt_status.NT_STATUS_PIPE_NOT_AVAILABLE}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			peer := &winregSMBPeer{}
			addResponse := func(msg *message.Message, status nt_status.NT_STATUS) {
				t.Helper()
				msg.Header.AddFlags(flags.SMB2_FLAGS_SERVER_TO_REDIR)
				msg.Header.Status = uint32(status)
				msg.Header.Credit = 1
				raw, err := msg.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				peer.responses = append(peer.responses, raw)
			}
			for _, status := range tt.openStatus {
				msg := message.NewMessage()
				if status != 0 {
					msg.SetCommand(commands.NewErrorResponse(codes.SMB2_CREATE))
				} else {
					created := commands.NewCreateResponse()
					created.FileId = types.SMB2_FILEID{Persistent: 1, Volatile: 2}
					msg.SetCommand(created)
				}
				addResponse(msg, status)
			}
			if tt.wantSuccess {
				reply := commands.NewIoctlResponse()
				reply.Output = bindAck(t)
				msg := message.NewMessage()
				msg.SetCommand(reply)
				addResponse(msg, 0)
				msg = message.NewMessage()
				msg.SetCommand(commands.NewCloseResponse())
				addResponse(msg, 0)
			}
			client := smb2.NewFromTransport(peer, net.IPv4(127, 0, 0, 1), 445)
			client.Session = &smb2.Session{Client: client, SessionId: 1, TreeId: 1}
			reg := rrp.New(winregSMBDialer{client})
			err := reg.Connect()
			if tt.wantSuccess {
				if err != nil || !reg.IsConnected() {
					t.Errorf("Connect error = %v, want successful bind", err)
				}
				if err == nil {
					if err := reg.Connect(); err != nil {
						t.Errorf("second Connect: %v", err)
					}
					if err := reg.Close(); err != nil {
						t.Errorf("Close: %v", err)
					}
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.openStatus[len(tt.openStatus)-1].String()) || reg.IsConnected() {
				t.Errorf("Connect error = %v, connected=%v", err, reg.IsConnected())
			}
			var creates, binds, closes int
			for _, cmd := range peer.commands {
				switch cmd {
				case codes.SMB2_CREATE:
					creates++
				case codes.SMB2_IOCTL:
					binds++
				case codes.SMB2_CLOSE:
					closes++
				}
			}
			wantBound := 0
			if tt.wantSuccess {
				wantBound = 1
			}
			if creates != len(tt.openStatus) || binds != wantBound || closes != wantBound || len(peer.responses) != 0 {
				t.Errorf("sent %d CREATEs, %d binds, %d CLOSEs, with %d queued responses left", creates, binds, closes, len(peer.responses))
			}
			if len(peer.createTimes) == 2 {
				if delay := peer.createTimes[1].Sub(peer.createTimes[0]); delay < time.Second {
					t.Errorf("retry after %s, want at least one second between pipe opens", delay)
				}
			}
		})
	}
}
