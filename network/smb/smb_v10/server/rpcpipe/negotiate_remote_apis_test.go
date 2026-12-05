package rpcpipe

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/capabilities"
	smb1client "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/tcp"
)

func TestNegotiateAdvertisesRemoteRPCAPIs(t *testing.T) {
	rpc := New(Options{})
	fs := server.NewMemoryFileSystem("FILES")
	for _, tc := range []struct {
		name  string
		share *server.Share
		want  bool
	}{
		{name: "disk share", share: &server.Share{Name: "files", Type: server.ShareTypeDisk, FS: fs}},
		{name: "generic IPC handler", share: &server.Share{Name: "IPC$", Type: server.ShareTypeNamedPipe, Pipes: ordinaryPipeHandler{}}},
		{name: "RPC on another share", share: &server.Share{Name: "other", Type: server.ShareTypeNamedPipe, Pipes: rpc}},
		{name: "disk share named IPC$", share: &server.Share{Name: "IPC$", Type: server.ShareTypeDisk, FS: fs, Pipes: rpc}},
		{name: "empty RPC handler", share: &server.Share{Name: "IPC$", Type: server.ShareTypeNamedPipe, Pipes: &Handler{}}},
		{name: "nil RPC handler", share: &server.Share{Name: "IPC$", Type: server.ShareTypeNamedPipe, Pipes: (*Handler)(nil)}},
		{name: "RPC on IPC$", share: &server.Share{Name: "ipc$", Type: server.ShareTypeNamedPipe, Pipes: rpc}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := server.NewServer(server.Config{AllowAnonymous: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.AddShare(tc.share); err != nil {
				t.Fatal(err)
			}

			serverSide, clientSide := net.Pipe()
			addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 445}
			served := make(chan struct{})
			go func() {
				defer close(served)
				_ = srv.ServeConn(tcp.NewTCPTransportFromConn(serverSide), addr)
			}()
			clientTransport := tcp.NewTCPTransportFromConn(clientSide)
			clientTransport.SetTimeout(5 * time.Second)
			t.Cleanup(func() {
				clientTransport.Close()
				srv.Close()
				select {
				case <-served:
				case <-time.After(3 * time.Second):
					t.Error("server did not stop serving the piped connection")
				}
			})

			client := smb1client.NewFromTransport(clientTransport, addr.IP, addr.Port)
			if err := client.Negotiate(); err != nil {
				t.Fatal(err)
			}
			caps := client.Connection.Server.Capabilities
			if got := caps&capabilities.CAP_RPC_REMOTE_APIS != 0; got != tc.want {
				t.Errorf("NEGOTIATE capabilities 0x%08x advertise remote RPC APIs = %t, want %t", uint32(caps), got, tc.want)
			}
		})
	}
}

type ordinaryPipeHandler struct{}

func (ordinaryPipeHandler) OpenPipe(string) (server.PipeSession, error) {
	return nil, errors.New("pipe not found")
}
