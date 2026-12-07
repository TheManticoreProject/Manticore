package rpcpipe

import (
	"encoding/binary"
	"strings"
	"testing"

	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	srvsvcfunctions "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0/functions"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

type rawServerInfoRequest struct {
	ServerName *[]uint16 `ndr:"unique,varying"`
	Level      ndr.DWORD
}

func (*rawServerInfoRequest) Opnum() uint16 { return srvsvc.OpnumNetrServerGetInfo }

func TestNetrServerGetInfoConfiguredMetadata(t *testing.T) {
	rpc := openInvoker(t, New(Options{ServerName: "FILEHOST", VersionMajor: 12, VersionMinor: 3}), "srvsvc")
	rpc.bind(srvsvcSyntax())
	t.Run("platform and name", func(t *testing.T) {
		info, err := srvsvcfunctions.NetrServerGetInfo(rpc, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if server := info.ServerInfo100; info.Tag != 100 || server == nil ||
			server.Sv100PlatformId != 500 || string(server.Sv100Name) != "FILEHOST" {
			t.Fatalf("unexpected level 100 reply: %+v", info.ServerInfo100)
		}
	})
	t.Run("version and file-server role", func(t *testing.T) {
		info, err := srvsvcfunctions.NetrServerGetInfo(rpc, "", 101)
		if err != nil {
			t.Fatal(err)
		}
		server := info.ServerInfo101
		if info.Tag != 101 || server == nil || server.Sv101PlatformId != 500 ||
			string(server.Sv101Name) != "FILEHOST" || server.Sv101VersionMajor != 12 ||
			server.Sv101VersionMinor != 3 || server.Sv101Type != 2 || string(server.Sv101Comment) != "" {
			t.Fatalf("unexpected level 101 reply: %+v", server)
		}
	})
	t.Run("name from configured SMB server", func(t *testing.T) {
		smb, err := server.NewServer(server.Config{ServerName: "CONFIGURED"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = smb.Close() })
		for _, test := range []struct{ override, want string }{
			{"", "CONFIGURED"},
			{"OVERRIDE", "OVERRIDE"},
		} {
			other := openInvoker(t, ForServer(smb, Options{ServerName: test.override}), "srvsvc")
			other.bind(srvsvcSyntax())
			info, err := srvsvcfunctions.NetrServerGetInfo(other, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			if info.ServerInfo100 == nil || string(info.ServerInfo100.Sv100Name) != test.want {
				t.Fatalf("expected server name %q: %+v", test.want, info.ServerInfo100)
			}
		}
	})
	t.Run("explicit server name", func(t *testing.T) {
		const alias = "FILE-ALIAS"
		for _, level := range []uint32{100, 101} {
			info, err := srvsvcfunctions.NetrServerGetInfo(rpc, alias, level)
			if err != nil {
				t.Fatal(err)
			}
			if level == 100 && (info.ServerInfo100 == nil || string(info.ServerInfo100.Sv100Name) != alias) ||
				level == 101 && (info.ServerInfo101 == nil || string(info.ServerInfo101.Sv101Name) != alias) {
				t.Fatalf("level %d did not return the supplied server name: %+v / %+v", level, info.ServerInfo100, info.ServerInfo101)
			}
		}
	})
	t.Run("longest valid server name", func(t *testing.T) {
		name := strings.Repeat("X", 1023)
		info, err := srvsvcfunctions.NetrServerGetInfo(rpc, name, 100)
		if err != nil {
			t.Fatal(err)
		}
		if info.ServerInfo100 == nil || string(info.ServerInfo100.Sv100Name) != name {
			t.Fatal("server name at the accepted length was omitted or changed")
		}
	})
	for _, tc := range []struct {
		name, serverName, status string
		level                    uint32
	}{
		{name: "unsupported level", level: 999, status: "ERROR_INVALID_LEVEL"},
		{name: "administrator level", level: 102, status: "ERROR_ACCESS_DENIED"},
		{name: "overlong server name", serverName: strings.Repeat("X", 1024), level: 100, status: "ERROR_INVALID_PARAMETER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := srvsvcfunctions.NetrServerGetInfo(rpc, tc.serverName, tc.level)
			if err == nil || !strings.Contains(err.Error(), tc.status) {
				t.Fatalf("server lookup returned %v, want %s", err, tc.status)
			}
			if uint32(info.Tag) != tc.level || info.ServerInfo100 != nil || info.ServerInfo101 != nil || info.ServerInfo102 != nil {
				t.Fatalf("server lookup error returned an unexpected info union: %+v", info)
			}
		})
	}
	t.Run("unterminated server name", func(t *testing.T) {
		units := []uint16{'L', 'A', 'B'}
		req := &rawServerInfoRequest{ServerName: &units, Level: 100}
		var reply struct {
			Info   mssrvs.SERVER_INFO
			Status ndr.DWORD `ndr:"retval"`
		}
		if err := rpc.Invoke(req, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Status != ndr.DWORD(win32.ERROR_INVALID_PARAMETER) || reply.Info.ServerInfo100 != nil {
			t.Fatalf("unterminated server name returned code %d and info %+v", reply.Status, reply.Info.ServerInfo100)
		}
	})
	t.Run("present empty server name", func(t *testing.T) {
		units := []uint16{0}
		req := &rawServerInfoRequest{ServerName: &units, Level: 100}
		var reply struct {
			Info   mssrvs.SERVER_INFO
			Status ndr.DWORD `ndr:"retval"`
		}
		if err := rpc.Invoke(req, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Status != 0 || reply.Info.ServerInfo100 == nil || reply.Info.ServerInfo100.Sv100Name != "" {
			t.Fatalf("present empty name returned code %d and info %+v", reply.Status, reply.Info.ServerInfo100)
		}
	})
	t.Run("malformed stub", func(t *testing.T) {
		err := rpc.callRaw(srvsvc.OpnumNetrServerGetInfo, []byte{1, 2, 3})
		if err == nil || !strings.Contains(err.Error(), "nca_s_fault_ndr") {
			t.Fatalf("malformed stub returned %v, want nca_s_fault_ndr", err)
		}
	})
	for _, tc := range []struct {
		name            string
		maximum, offset uint32
		valid           bool
	}{
		{name: "count exceeds maximum", maximum: 3},
		{name: "nonzero offset", maximum: 5, offset: 1},
		{name: "capacity exceeds count", maximum: 5, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units := []uint16{'L', 'A', 'B', 0}
			stub, err := ndr.Marshal(&rawServerInfoRequest{ServerName: &units, Level: 100})
			if err != nil {
				t.Fatal(err)
			}
			binary.LittleEndian.PutUint32(stub[4:8], tc.maximum)
			binary.LittleEndian.PutUint32(stub[8:12], tc.offset)
			err = rpc.callRaw(srvsvc.OpnumNetrServerGetInfo, stub)
			if tc.valid {
				if err != nil {
					t.Fatalf("valid string framing returned %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "nca_s_fault_ndr") {
				t.Fatalf("malformed string framing returned %v, want nca_s_fault_ndr", err)
			}
		})
	}
}
