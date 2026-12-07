package client

import (
	"bytes"
	"io"
	"slices"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/signing"
)

func TestReadFileUsesLargeReadCapabilityOnlyOnUnsignedDiskTrees(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service string
		large   bool
		signed  bool
		length  int
		want    uint16
	}{
		{"unsigned disk with capability", "A:\x00NTFS\x00", true, false, 0, 60928},
		{"unsigned disk at EOF", "A:\x00NTFS\x00", true, false, 8192, 60928},
		{"signed disk with capability", "A:\x00NTFS\x00", true, true, 0, 16132},
		{"unsigned disk without capability", "A:\x00NTFS\x00", false, false, 0, 16132},
		{"unsigned named pipe", "IPC\x00", true, false, 0, 16132},
		{"unknown tree", "", true, false, 0, 16132},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := bytes.Repeat([]byte{0x39}, tc.length)
			tr := &recordingTransport{response: largeReadReply(t, payload)}
			c := &Client{
				Transport:  tr,
				Connection: &Connection{Server: &Server{MaxBufferSize: 16644}},
				Session:    &Session{SessionUID: 1, TreeID: 1},
			}
			if tc.service != "" {
				c.Connection.TreeConnectTable = map[uint16]interface{}{
					1: &commands.TreeConnectAndxResponse{Service: []byte(tc.service)},
				}
			}
			if tc.large {
				c.Connection.Server.Capabilities = capabilities.CAP_LARGE_READX
			}
			if tc.signed {
				c.Connection.IsSigningActive = true
				c.Connection.SigningSessionKey = []byte("test signing key")
				signing.Sign(c.Connection.SigningSessionKey, tr.response, signing.ResponseSequenceNumber(0))
			}
			if got, err := c.ReadFile(0x4242, 0, 70000); err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("ReadFile = %d bytes, %v, want %d bytes", len(got), err, len(payload))
			}
			if got := largeReadRequestSizes(t, tr.sent); !slices.Equal(got, []uint16{tc.want}) {
				t.Errorf("ReadAndx request sizes = %v, want [%d]", got, tc.want)
			}
		})
	}
}

func TestReadFileContinuesAfterPeerCapsAnOversizedRead(t *testing.T) {
	tr := &queuedReadReplies{}
	var payload []byte
	for i, size := range []int{20000, 16132, 16132, 16132, 1604} {
		chunk := bytes.Repeat([]byte{byte(i + 1)}, size)
		payload = append(payload, chunk...)
		tr.replies = append(tr.replies, largeReadReply(t, chunk))
	}
	c := &Client{
		Transport: tr,
		Connection: &Connection{
			Server: &Server{MaxBufferSize: 16644, Capabilities: capabilities.CAP_LARGE_READX},
			TreeConnectTable: map[uint16]interface{}{
				1: &commands.TreeConnectAndxResponse{Service: []byte("A:\x00")},
			},
		},
		Session: &Session{SessionUID: 1, TreeID: 1},
	}
	got, err := c.ReadFile(0x4242, 0, uint32(len(payload)))
	if err != nil || !bytes.Equal(got, payload) {
		t.Errorf("ReadFile = %d bytes, %v, want all %d bytes in order", len(got), err, len(payload))
	}
	want := []uint16{60928, 16132, 16132, 16132, 1604}
	if sizes := largeReadRequestSizes(t, tr.sent); !slices.Equal(sizes, want) {
		t.Errorf("ReadAndx request sizes = %v, want %v", sizes, want)
	}
}

type queuedReadReplies struct {
	recordingTransport
	replies [][]byte
}

func (tr *queuedReadReplies) Receive() ([]byte, error) {
	if len(tr.replies) == 0 {
		return nil, io.EOF
	}
	raw := tr.replies[0]
	tr.replies = tr.replies[1:]
	return raw, nil
}

func largeReadReply(t *testing.T, data []byte) []byte {
	t.Helper()
	response := commands.NewReadAndxResponse()
	response.Data = data
	msg := message.NewMessage()
	msg.Header.SetFlags(flags.FLAGS_REPLY)
	msg.AddCommand(response)
	raw, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func largeReadRequestSizes(t *testing.T, requests [][]byte) []uint16 {
	t.Helper()
	var sizes []uint16
	for _, raw := range requests {
		msg := message.NewMessage()
		if err := msg.Unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, msg.Command.(*commands.ReadAndxRequest).MaxCountOfBytesToReturn)
	}
	return sizes
}
