package rpcpipe

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/nt"
	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	srvsvcfunctions "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0/functions"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

func TestNetrShareEnumPrivilegedMetadata(t *testing.T) {
	const password = "unit-share-metadata-password"
	const reportPath = `C:\Configured\🚀`
	descriptor, err := server.NewReflectiveSecurityProvider(false).SecurityDescriptor("",
		server.OwnerSecurityInformation|server.GroupSecurityInformation|server.DaclSecurityInformation)
	if err != nil {
		t.Fatal(err)
	}
	var detailCalls atomic.Int32
	source := func(shareName string) mssrvs.SHARE_INFO_502_I {
		detailCalls.Add(1)
		if shareName != "files" {
			return mssrvs.SHARE_INFO_502_I{}
		}
		return mssrvs.SHARE_INFO_502_I{
			Shi502Netname: "ignore-source-name", Shi502Type: 0xffffffff, Shi502Remark: "ignore-source-comment",
			Shi502Permissions: 0xff, Shi502MaxUses: 40, Shi502CurrentUses: 3,
			Shi502Path: reportPath, Shi502Passwd: "ignore-source-password",
			Shi502Reserved: 1, Shi502SecurityDescriptor: descriptor,
		}
	}
	options := Options{
		Shares: func() []ShareEntry {
			return []ShareEntry{
				{Name: "files", Comment: "public remark", Type: 0x0E000000},
				{Name: "other", Comment: strings.Repeat("second share ", 6)},
			}
		},
		AuthorizeSrvsvc: func(domain, user string, opnum uint16, level uint32) bool {
			return domain == "LAB" && user == "admin" && opnum == srvsvc.OpnumNetrShareEnum && (level == 2 || level == 502)
		},
	}
	// Use the signed wire path on main as well, where the details hook is absent.
	if field := reflect.ValueOf(&options).Elem().FieldByName("ShareDetails"); field.IsValid() {
		field.Set(reflect.ValueOf(source))
	}
	config := server.Config{
		SigningPolicy: server.SigningRequired,
		Authenticator: server.StaticAccounts(
			server.Account{Domain: "LAB", Username: "admin", NTHash: nt.NTHash(password)},
			server.Account{Domain: "LAB", Username: "analyst", NTHash: nt.NTHash(password)},
		),
	}
	address := startSrvsvcAuthorizationServer(t, config, New(options))

	t.Run("level 2", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
		info, total, _, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(2), maxPreferredLength, nil)
		if err != nil || total != 2 || info.ShareInfo.Level2 == nil || len(info.ShareInfo.Level2.Buffer) != 2 {
			t.Fatalf("authorized level 2 enumerated %d shares: %v", total, err)
		}
		entries := info.ShareInfo.Level2.Buffer
		want := mssrvs.SHARE_INFO_2{
			Shi2Netname: "files", Shi2Remark: "public remark", Shi2Path: reportPath, Shi2MaxUses: 40, Shi2CurrentUses: 3,
		}
		if entries[0] != want || entries[1].Shi2Netname != "other" || entries[1].Shi2Path != "" {
			t.Errorf("unexpected level 2 metadata: %+v", entries)
		}
	})

	t.Run("level 502 resumes with the next share", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
		zero := ndr.DWORD(0)
		info, total, resume, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(502), 300, &zero)
		if err != nil || total != 2 || resume == nil || *resume != 1 || info.ShareInfo.Level502 == nil || len(info.ShareInfo.Level502.Buffer) != 1 {
			t.Fatalf("authorized level 502 did not return a resumable single-share page: total=%d resume=%v error=%v", total, resume, err)
		}
		entry := info.ShareInfo.Level502.Buffer[0]
		if entry.Shi502Netname != "files" || entry.Shi502Type != 0 || entry.Shi502Remark != "public remark" ||
			entry.Shi502Path != reportPath || entry.Shi502Passwd != "" || entry.Shi502Permissions != 0 ||
			entry.Shi502MaxUses != 40 || entry.Shi502CurrentUses != 3 || entry.Shi502Reserved != ndr.DWORD(len(descriptor)) ||
			!bytes.Equal(entry.Shi502SecurityDescriptor, descriptor) {
			t.Errorf("unexpected level 502 metadata or security descriptor: %+v", entry)
		}
		info, total, resume, err = srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(502), maxPreferredLength, resume)
		if err != nil || total != 1 || resume == nil || *resume != 0 || info.ShareInfo.Level502 == nil || len(info.ShareInfo.Level502.Buffer) != 1 ||
			info.ShareInfo.Level502.Buffer[0].Shi502Netname != "other" || len(info.ShareInfo.Level502.Buffer[0].Shi502SecurityDescriptor) != 0 {
			t.Fatalf("level 502 missed the final share or exposed unconfigured metadata: total=%d resume=%v error=%v", total, resume, err)
		}
	})
	t.Run("preferred budget counts UTF16 units", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
		zero := ndr.DWORD(0)
		// Both level 2 entries use 420 bytes. Counting the rocket in the first
		// path as a single UTF-16 unit incorrectly makes them fit in 418.
		info, total, resume, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(2), 418, &zero)
		if err != nil || total != 2 || resume == nil || *resume != 1 || info.ShareInfo.Level2 == nil || len(info.ShareInfo.Level2.Buffer) != 1 {
			t.Fatalf("UTF-16 path did not consume its full budget: total=%d resume=%v error=%v", total, resume, err)
		}
	})

	t.Run("budget below one entry is refused", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
		zero := ndr.DWORD(0)
		for _, level := range []ndr.DWORD{2, 502} {
			info, total, resume, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(level), 1, &zero)
			if err == nil || !strings.Contains(err.Error(), "NERR_BufTooSmall") || total != 0 || resume == nil || *resume != 0 ||
				info.ShareInfo.Level2 != nil || info.ShareInfo.Level502 != nil {
				t.Errorf("unexpected result for a one-byte budget at level %d: total=%d resume=%v error=%v", level, total, resume, err)
			}
		}
	})

	t.Run("unprivileged and basic calls do not read details", func(t *testing.T) {
		rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "analyst", password, true)
		before := detailCalls.Load()
		for _, level := range []ndr.DWORD{2, 502} {
			info, total, _, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(level), maxPreferredLength, nil)
			if err == nil || !strings.Contains(err.Error(), "ERROR_ACCESS_DENIED") || total != 0 ||
				info.ShareInfo.Level2 != nil || info.ShareInfo.Level502 != nil {
				t.Errorf("privileged level %d reached an analyst: %+v, %v", level, info.ShareInfo, err)
			}
		}
		if _, total, _, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(1), maxPreferredLength, nil); err != nil || total != 2 {
			t.Fatalf("basic enumeration failed for the analyst: %v", err)
		}
		if detailCalls.Load() != before {
			t.Fatal("an unprivileged or basic request queried protected metadata")
		}
	})

	t.Run("invalid descriptor is refused", func(t *testing.T) {
		invalidDACL := bytes.Clone(descriptor)
		invalidDACL[binary.LittleEndian.Uint32(invalidDACL[16:20])] = 0xff
		// Self-relative descriptor with a SACL at offset 20. The SACL has
		// an eight-byte header and zero entries, but an invalid revision.
		invalidSACL := []byte{1, 0, 0x10, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 20, 0, 0, 0, 0, 0, 0, 0,
			0xff, 0, 8, 0, 0, 0, 0, 0}
		invalidOwner := bytes.Clone(descriptor)
		invalidOwner[binary.LittleEndian.Uint32(invalidOwner[4:8])] = 0xff
		invalidGroup := bytes.Clone(descriptor)
		invalidGroup[binary.LittleEndian.Uint32(invalidGroup[8:12])] = 0xff
		daclNotPresent := bytes.Clone(descriptor)
		daclNotPresent[2] &^= 0x04
		saclNotPresent := bytes.Clone(invalidSACL)
		saclNotPresent[20] = 2
		saclNotPresent[2] &^= 0x10
		for _, tc := range []struct {
			name       string
			descriptor []byte
		}{
			{name: "truncated descriptor", descriptor: []byte{1, 0, 0}},
			{name: "invalid DACL revision", descriptor: invalidDACL},
			{name: "invalid SACL revision", descriptor: invalidSACL},
			{name: "invalid owner SID revision", descriptor: invalidOwner},
			{name: "invalid group SID revision", descriptor: invalidGroup},
			{name: "DACL offset without presence flag", descriptor: daclNotPresent},
			{name: "SACL offset without presence flag", descriptor: saclNotPresent},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if field := reflect.ValueOf(&options).Elem().FieldByName("ShareDetails"); field.IsValid() {
					field.Set(reflect.ValueOf(func(string) mssrvs.SHARE_INFO_502_I {
						return mssrvs.SHARE_INFO_502_I{Shi502SecurityDescriptor: tc.descriptor}
					}))
				}
				address := startSrvsvcAuthorizationServer(t, config, New(options))
				rpc := bindSrvsvcAuthorizationClient(t, address, "LAB", "admin", password, true)
				info, total, _, err := srvsvcfunctions.NetrShareEnum(rpc, "", netrShareEnumInput(502), maxPreferredLength, nil)
				if err == nil || !strings.Contains(err.Error(), "ERROR_INVALID_SECURITY_DESCR") || total != 0 || info.ShareInfo.Level502 != nil {
					t.Fatalf("invalid descriptor returned an unexpected result: %+v, %v", info.ShareInfo, err)
				}
			})
		}
	})
}

func netrShareEnumInput(level ndr.DWORD) mssrvs.SHARE_ENUM_STRUCT {
	argument := mssrvs.SHARE_ENUM_STRUCT{Level: level, ShareInfo: mssrvs.SHARE_ENUM_UNION{Tag: level}}
	switch level {
	case 1:
		argument.ShareInfo.Level1 = &mssrvs.SHARE_INFO_1_CONTAINER{}
	case 2:
		argument.ShareInfo.Level2 = &mssrvs.SHARE_INFO_2_CONTAINER{}
	case 502:
		argument.ShareInfo.Level502 = &mssrvs.SHARE_INFO_502_CONTAINER{}
	}
	return argument
}
