package ms_rrp_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	winreg "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/338cd001-2244-31f1-aaaa-900038001003/1.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
)

func TestQueryValueByPathSendsCapacityWithoutInputData(t *testing.T) {
	type queryResponse struct {
		Type   *ndr.DWORD `ndr:"unique"`
		Data   []byte     `ndr:"unique,varying"`
		Size   *ndr.DWORD `ndr:"unique"`
		Length *ndr.DWORD `ndr:"unique"`
		Status ndr.DWORD  `ndr:"retval"`
	}

	ft := &fakeTransport{}
	reg := connected(t, ft)
	defer reg.Close()
	handle := bytes.Repeat([]byte{0x5a}, 20)
	ft.queue(responsePDU(t, 2, le32(handle, 0))) // OpenLocalMachine

	want := bytes.Repeat([]byte{0x12, 0x34}, 300)
	valueType := ndr.DWORD(3) // REG_BINARY
	required := ndr.DWORD(len(want))
	var zero ndr.DWORD
	small, err := ndr.Marshal(&queryResponse{
		Type: &valueType, Size: &required, Length: &zero, Status: ndr.DWORD(win32.ERROR_MORE_DATA),
	})
	if err != nil {
		t.Fatal(err)
	}
	full, err := ndr.Marshal(&queryResponse{
		Type: &valueType, Data: want, Size: &required, Length: &required,
	})
	if err != nil {
		t.Fatal(err)
	}
	ft.queue(responsePDU(t, 3, small))
	ft.queue(responsePDU(t, 4, full))
	ft.queue(responsePDU(t, 5, le32(make([]byte, 20), 0))) // CloseKey

	got, err := reg.QueryValueByPath("HKLM", "Example")
	if err != nil || got.Type != 3 || !bytes.Equal(got.Data, want) {
		t.Fatalf("QueryValueByPath returned type %d and %d bytes, err=%v", got.Type, len(got.Data), err)
	}
	if len(ft.sent) != 5 {
		t.Fatalf("sent %d PDUs, want bind, open, two queries and close", len(ft.sent))
	}
	for i, capacity := range []uint32{256, uint32(required)} {
		var req pdu.Request
		if _, err := req.Unmarshal(ft.sent[i+2]); err != nil {
			t.Fatal(err)
		}
		if req.Opnum != winreg.OpnumBaseRegQueryValue || len(req.Stub) < 32 {
			t.Fatalf("request %d opnum %d stub length %d", i, req.Opnum, len(req.Stub))
		}
		if len(req.Stub) != 96 {
			t.Errorf("query %d stub length = %d, want 96 bytes without array elements", i, len(req.Stub))
		}
		// When the data body is empty, the stub ends with the non-NULL data
		// referent, its three array bounds, then the two DWORD referents and values.
		tail := req.Stub[len(req.Stub)-32:]
		word := func(index int) uint32 { return binary.LittleEndian.Uint32(tail[index*4:]) }
		if word(0) == 0 || word(1) != capacity || word(2) != 0 || word(3) != 0 ||
			word(4) == 0 || word(5) != capacity || word(6) == 0 || word(7) != 0 {
			t.Errorf("query %d with capacity %d transmitted an unexpected data array or count: stub length %d, tail %x",
				i, capacity, len(req.Stub), tail)
		}
	}
}
