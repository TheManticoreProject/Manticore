package ms_rrp_test

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	winreg "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/338cd001-2244-31f1-aaaa-900038001003/1.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	msdtyp "github.com/TheManticoreProject/Manticore/windows/ms-dtyp"
)

type enumValueRetryResponse struct {
	Name   msdtyp.RPC_UNICODE_STRING
	Type   *ndr.DWORD `ndr:"unique"`
	Data   []byte     `ndr:"unique,varying"`
	Size   *ndr.DWORD `ndr:"unique"`
	Length *ndr.DWORD `ndr:"unique"`
	Status ndr.DWORD  `ndr:"retval"`
}

func TestRegistryRejectsOversizedValueRetryHint(t *testing.T) {
	for _, mode := range []string{"query", "enumeration"} {
		t.Run(mode, func(t *testing.T) {
			defer func() {
				if problem := recover(); problem != nil {
					t.Errorf("oversized value retry hint caused a panic: %v", problem)
				}
			}()
			ft := &fakeTransport{}
			reg := connected(t, ft)
			defer reg.Close()
			ft.queue(responsePDU(t, 2, le32(bytes.Repeat([]byte{0x5a}, 20), 0)))

			huge := ndr.DWORD(0x80000000)
			status := ndr.DWORD(win32.ERROR_MORE_DATA)
			var response any = &enumValueRetryResponse{Size: &huge, Status: status}
			if mode == "query" {
				response = &struct {
					Type   *ndr.DWORD `ndr:"unique"`
					Data   []byte     `ndr:"unique,varying"`
					Size   *ndr.DWORD `ndr:"unique"`
					Length *ndr.DWORD `ndr:"unique"`
					Status ndr.DWORD  `ndr:"retval"`
				}{Size: &huge, Status: status}
			}
			raw, err := ndr.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			ft.queue(responsePDU(t, 3, raw))
			ft.queue(responsePDU(t, 4, le32(make([]byte, 20), 0)))
			if mode == "query" {
				_, err = reg.QueryValueByPath("HKLM", "Example")
			} else {
				_, err = reg.EnumValuesByPath("HKLM")
			}
			if err == nil || !strings.Contains(err.Error(), "exceeds protocol limit") {
				t.Errorf("got %v, want explicit capacity limit error", err)
			}
			if len(ft.sent) != 4 {
				t.Errorf("sent %d PDUs, want bind, open, first request and close", len(ft.sent))
			}
		})
	}
}

func TestEnumValuesRetriesWithOutputCapacityOnly(t *testing.T) {
	ft := &fakeTransport{}
	reg := connected(t, ft)
	defer reg.Close()
	ft.queue(responsePDU(t, 2, le32(bytes.Repeat([]byte{0x5a}, 20), 0)))

	// A valid peer can ask for the maximum representable capacity and then
	// return a shorter value if it changes between the two requests.
	capacity := ndr.DWORD(0x04000000)
	kind, decoded := ndr.DWORD(3), ndr.DWORD(4)
	for i, response := range []enumValueRetryResponse{
		{Size: &capacity, Status: ndr.DWORD(win32.ERROR_MORE_DATA)},
		{Name: msdtyp.NewUnicodeString("Example\x00"), Type: &kind, Data: []byte{1, 2, 3, 4}, Size: &decoded, Length: &decoded},
		{Status: ndr.DWORD(win32.ERROR_NO_MORE_ITEMS)},
	} {
		raw, err := ndr.Marshal(&response)
		if err != nil {
			t.Fatal(err)
		}
		ft.queue(responsePDU(t, uint32(3+i), raw))
	}
	ft.queue(responsePDU(t, 6, le32(make([]byte, 20), 0)))
	got, err := reg.EnumValuesByPath("HKLM")
	if err != nil || len(got) != 1 || got[0].Name != "Example" ||
		got[0].Value.Type != 3 || !bytes.Equal(got[0].Value.Data, []byte{1, 2, 3, 4}) {
		t.Fatalf("EnumValuesByPath returned %+v, err=%v", got, err)
	}
	if len(ft.sent) != 6 {
		t.Fatalf("sent %d PDUs, want bind, open, three enumeration calls and close", len(ft.sent))
	}
	for i, size := range []uint32{1024, uint32(capacity), uint32(capacity)} {
		var req pdu.Request
		if _, err := req.Unmarshal(ft.sent[i+2]); err != nil {
			t.Fatal(err)
		}
		if req.Opnum != winreg.OpnumBaseRegEnumValue || len(req.Stub) < 32 {
			t.Fatalf("request %d opnum %d stub length %d", i, req.Opnum, len(req.Stub))
		}
		tail := req.Stub[len(req.Stub)-32:]
		word := func(index int) uint32 { return binary.LittleEndian.Uint32(tail[index*4:]) }
		if word(0) == 0 || word(1) != size || word(2) != 0 || word(3) != 0 ||
			word(4) == 0 || word(5) != size || word(6) == 0 || word(7) != 0 {
			t.Errorf("entry %d with capacity %d transmitted an unexpected array or count: tail %x", i, size, tail)
		}
	}
}
