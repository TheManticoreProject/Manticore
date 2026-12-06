package rpcpipe

import (
	"strings"
	"testing"

	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	srvsvcfunctions "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0/functions"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

type rawShareInfoRequest struct {
	ServerName *ndr.WSTR `ndr:"unique"`
	NetName    []uint16  `ndr:"inline,varying"`
	Level      ndr.DWORD
}

func (*rawShareInfoRequest) Opnum() uint16 { return srvsvc.OpnumNetrShareGetInfo }

func TestNetrShareGetInfoConfiguredShare(t *testing.T) {
	shares := []ShareEntry{
		{Name: "PUBLIC", Comment: "Public files", Type: STYPE_DISKTREE},
		{Name: "IPC$", Comment: "Remote IPC", Type: STYPE_IPC | STYPE_SPECIAL | 0x0E000000},
		{Name: "SCRATCH", Type: STYPE_DISKTREE},
		{Name: "K", Comment: "ASCII share", Type: STYPE_DISKTREE},
		{Name: "K", Comment: "Kelvin share", Type: STYPE_DISKTREE},
		{Name: "�", Comment: "Replacement character share", Type: STYPE_DISKTREE},
		{Name: "�A", Comment: "Replacement character and suffix share", Type: STYPE_DISKTREE},
		{Name: "𝄞", Comment: "Supplementary character share", Type: STYPE_DISKTREE},
	}
	rpc := openInvoker(t, testHandler(shares...), "srvsvc")
	rpc.bind(srvsvcSyntax())

	t.Run("name only", func(t *testing.T) {
		info, err := srvsvcfunctions.NetrShareGetInfo(rpc, "", "public", 0)
		if err != nil {
			t.Fatal(err)
		}
		if info.Tag != 0 || info.ShareInfo0 == nil || string(info.ShareInfo0.Shi0Netname) != "PUBLIC" {
			t.Fatalf("level 0 did not report the configured share name: %+v", info)
		}
	})
	t.Run("name type and remark", func(t *testing.T) {
		info, err := srvsvcfunctions.NetrShareGetInfo(rpc, `\\fileserver`, "ipc$", 1)
		if err != nil {
			t.Fatal(err)
		}
		share := info.ShareInfo1
		if info.Tag != 1 || share == nil || string(share.Shi1Netname) != "IPC$" ||
			uint32(share.Shi1Type) != STYPE_IPC|STYPE_SPECIAL || string(share.Shi1Remark) != "Remote IPC" {
			t.Fatalf("level 1 returned %+v (%+v), want IPC$ with its ordinary type and comment", info, share)
		}
	})
	t.Run("empty remark", func(t *testing.T) {
		info, err := srvsvcfunctions.NetrShareGetInfo(rpc, "", "SCRATCH", 1)
		if err != nil {
			t.Fatal(err)
		}
		if share := info.ShareInfo1; share == nil || string(share.Shi1Remark) != "" {
			t.Fatalf("level 1 populated a remark that the caller did not configure: %+v", share)
		}
	})
	t.Run("share registry case rules", func(t *testing.T) {
		for _, want := range shares[3:] {
			info, err := srvsvcfunctions.NetrShareGetInfo(rpc, "", want.Name, 1)
			if err != nil {
				t.Fatal(err)
			}
			share := info.ShareInfo1
			if share == nil || string(share.Shi1Netname) != want.Name || string(share.Shi1Remark) != want.Comment {
				t.Fatalf("lookup for %q returned %+v, want the registered share %+v", want.Name, share, want)
			}
		}
	})

	for _, tc := range []struct {
		name, share, status string
		level               ndr.DWORD
	}{
		{name: "unknown name", share: "MISSING", level: 1, status: "NERR_NetNameNotFound"},
		{name: "empty name", level: 1, status: "ERROR_INVALID_PARAMETER"},
		{name: "embedded terminator", share: "PUBLIC\x00tail", level: 1, status: "ERROR_INVALID_PARAMETER"},
		{name: "unsupported level", share: "PUBLIC", level: 502, status: "ERROR_INVALID_LEVEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := srvsvcfunctions.NetrShareGetInfo(rpc, "", tc.share, tc.level)
			if err == nil || !strings.Contains(err.Error(), tc.status) {
				t.Fatalf("lookup returned %v, want %s", err, tc.status)
			}
			if info.Tag != tc.level || info.ShareInfo0 != nil || info.ShareInfo1 != nil || info.ShareInfo502 != nil {
				t.Fatalf("lookup error returned an unexpected info union: %+v", info)
			}
		})
	}
	for _, malformed := range []struct {
		name  string
		units []uint16
	}{
		{name: "unterminated name", units: []uint16{'P', 'U', 'B', 'L', 'I', 'C'}},
		{name: "unpaired high surrogate", units: []uint16{0xD800, 0}},
		{name: "unpaired low surrogate", units: []uint16{0xDC00, 0}},
		{name: "invalid surrogate pair", units: []uint16{0xD800, 'A', 0}},
	} {
		t.Run(malformed.name, func(t *testing.T) {
			request := &rawShareInfoRequest{NetName: malformed.units, Level: 1}
			var reply struct {
				Info   mssrvs.SHARE_INFO
				Status ndr.DWORD `ndr:"retval"`
			}
			if err := rpc.Invoke(request, &reply); err != nil {
				t.Fatal(err)
			}
			if reply.Status != ndr.DWORD(win32.ERROR_INVALID_PARAMETER) || reply.Info.ShareInfo1 != nil {
				t.Fatalf("malformed name returned code %d and share %+v", reply.Status, reply.Info.ShareInfo1)
			}
		})
	}
	t.Run("malformed stub", func(t *testing.T) {
		err := rpc.callRaw(srvsvc.OpnumNetrShareGetInfo, []byte{1, 2, 3})
		if err == nil || !strings.Contains(err.Error(), "nca_s_fault_ndr") {
			t.Fatalf("malformed stub returned %v, want nca_s_fault_ndr", err)
		}
	})
}
