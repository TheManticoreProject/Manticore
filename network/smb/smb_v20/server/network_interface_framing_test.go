package server_test

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
)

type interfaceQueryWireRequest struct {
	*commands.IoctlRequest
	inputOffset uint32
	outputCount uint32
}

func (q interfaceQueryWireRequest) Marshal() ([]byte, error) {
	body, err := q.IoctlRequest.Marshal()
	if err != nil {
		return nil, err
	}
	if q.inputOffset != 0 {
		body = append(body, 0)
		binary.LittleEndian.PutUint32(body[24:28], q.inputOffset)
	}
	binary.LittleEndian.PutUint32(body[40:44], q.outputCount)
	return body, nil
}

func TestSMB3NetworkInterfaceFraming(t *testing.T) {
	config := server.Config{RequireSigning: true}
	setTestNetworkInterfaces(&config, []advertisedInterface{{7, netip.MustParseAddr("192.0.2.7"), 1000000000, false}})
	_, port := startServer(t, config)
	c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"undercharged", "summed response counts", "summed request counts", "unaligned input offset"} {
		t.Run(name, func(t *testing.T) {
			q := commands.NewIoctlRequest()
			q.CtlCode = filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO
			q.FileId = types.SMB2_FILEID{Persistent: ^uint64(0), Volatile: ^uint64(0)}
			q.Flags = commands.SMB2_0_IOCTL_IS_FSCTL
			q.MaxOutputResponse = 65537
			msg := c.NewRequest(q)
			msg.Header.CreditCharge = 1
			switch name {
			case "summed response counts":
				q.MaxInputResponse, q.MaxOutputResponse = 1, 65536
			case "summed request counts":
				q.Input = []byte{0x41}
				q.MaxOutputResponse = 152
				msg.SetCommand(interfaceQueryWireRequest{IoctlRequest: q, outputCount: 65536})
			case "unaligned input offset":
				q.Input = []byte{0x41}
				q.MaxOutputResponse = 152
				msg.SetCommand(interfaceQueryWireRequest{IoctlRequest: q, inputOffset: 121})
			}
			answers, err := c.SendUnrelatedCompound([]*message.Message{msg, c.NewRequest(commands.NewEchoRequest())})
			if err != nil {
				t.Fatal(err)
			}
			if got := nt_status.NT_STATUS(answers[0].Header.Status); got != nt_status.NT_STATUS_INVALID_PARAMETER {
				t.Errorf("signed interface query = %s, want STATUS_INVALID_PARAMETER", got)
			}
		})
	}
}
