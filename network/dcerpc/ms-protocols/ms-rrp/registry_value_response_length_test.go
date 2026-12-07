package ms_rrp_test

import (
	"bytes"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	msdtyp "github.com/TheManticoreProject/Manticore/windows/ms-dtyp"
)

func TestRegistryValueResponseLengthIsBoundedByDecodedData(t *testing.T) {
	type queryResponse struct {
		Type   *ndr.DWORD `ndr:"unique"`
		Data   []byte     `ndr:"unique,varying"`
		Size   *ndr.DWORD `ndr:"unique"`
		Length *ndr.DWORD `ndr:"unique"`
		Status ndr.DWORD  `ndr:"retval"`
	}
	type enumResponse struct {
		Name   msdtyp.RPC_UNICODE_STRING
		Type   *ndr.DWORD `ndr:"unique"`
		Data   []byte     `ndr:"unique,varying"`
		Size   *ndr.DWORD `ndr:"unique"`
		Length *ndr.DWORD `ndr:"unique"`
		Status ndr.DWORD  `ndr:"retval"`
	}
	data := []byte{1, 2, 3, 4}
	kind, decoded := ndr.DWORD(3), ndr.DWORD(len(data))
	for _, tt := range []struct {
		name        string
		claimed     ndr.DWORD
		expectedLen int
	}{
		{"high bit set", 0x80000000, 4},
		{"maximum DWORD", 0xffffffff, 4},
		{"valid short length", 2, 2},
		{"zero length", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("query", func(t *testing.T) {
				defer func() {
					if problem := recover(); problem != nil {
						t.Errorf("QueryValueByPath panicked on response length %#x: %v", tt.claimed, problem)
					}
				}()
				ft := &fakeTransport{}
				reg := connected(t, ft)
				defer reg.Close()
				ft.queue(responsePDU(t, 2, le32(bytes.Repeat([]byte{0x5a}, 20), 0)))
				reply, err := ndr.Marshal(&queryResponse{Type: &kind, Data: data, Size: &tt.claimed, Length: &decoded})
				if err != nil {
					t.Fatal(err)
				}
				ft.queue(responsePDU(t, 3, reply))
				ft.queue(responsePDU(t, 4, le32(make([]byte, 20), 0)))
				got, err := reg.QueryValueByPath("HKLM", "Example")
				if err != nil || got.Type != 3 || !bytes.Equal(got.Data, data[:tt.expectedLen]) {
					t.Errorf("QueryValueByPath returned %+v, err=%v", got, err)
				}
			})
			t.Run("enumeration", func(t *testing.T) {
				defer func() {
					if problem := recover(); problem != nil {
						t.Errorf("EnumValuesByPath panicked on response length %#x: %v", tt.claimed, problem)
					}
				}()
				ft := &fakeTransport{}
				reg := connected(t, ft)
				defer reg.Close()
				ft.queue(responsePDU(t, 2, le32(bytes.Repeat([]byte{0x5a}, 20), 0)))
				reply, err := ndr.Marshal(&enumResponse{
					Name: msdtyp.NewUnicodeString("Example\x00"), Type: &kind, Data: data, Size: &tt.claimed, Length: &decoded,
				})
				if err != nil {
					t.Fatal(err)
				}
				done, err := ndr.Marshal(&enumResponse{Status: ndr.DWORD(win32.ERROR_NO_MORE_ITEMS)})
				if err != nil {
					t.Fatal(err)
				}
				ft.queue(responsePDU(t, 3, reply))
				ft.queue(responsePDU(t, 4, done))
				ft.queue(responsePDU(t, 5, le32(make([]byte, 20), 0)))
				got, err := reg.EnumValuesByPath("HKLM")
				if err != nil || len(got) != 1 || got[0].Name != "Example" ||
					got[0].Value.Type != 3 || !bytes.Equal(got[0].Value.Data, data[:tt.expectedLen]) {
					t.Errorf("EnumValuesByPath returned %+v, err=%v", got, err)
				}
			})
		})
	}
}
