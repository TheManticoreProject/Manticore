package server_test

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
)

type advertisedInterface struct {
	index uint32
	addr  netip.Addr
	speed uint64
	rss   bool
}

type interfaceQueryCapture struct {
	transport.Transport
	response []byte
}

func (c *interfaceQueryCapture) Receive() ([]byte, error) {
	frame, err := c.Transport.Receive()
	c.response = frame
	return frame, err
}

func setTestNetworkInterfaces(config *server.Config, rows []advertisedInterface) {
	// Keep the signed wire test runnable on revisions before the option exists.
	field := reflect.ValueOf(config).Elem().FieldByName("NetworkInterfaces")
	if !field.IsValid() {
		return
	}
	records := reflect.MakeSlice(field.Type(), len(rows), len(rows))
	for i, row := range rows {
		record := records.Index(i)
		record.FieldByName("Index").SetUint(uint64(row.index))
		record.FieldByName("Address").Set(reflect.ValueOf(row.addr))
		record.FieldByName("LinkSpeed").SetUint(row.speed)
		record.FieldByName("RSS").SetBool(row.rss)
	}
	field.Set(records)
}

func TestSMB3NetworkInterfaceQuery(t *testing.T) {
	entries := []advertisedInterface{
		{7, netip.MustParseAddr("192.0.2.7"), 1000000000, true},
		{7, netip.MustParseAddr("2001:db8::7"), 1000000000, true},
		{11, netip.MustParseAddr("198.51.100.11"), 100000000, false},
	}
	const recordLen = 152
	id := types.SMB2_FILEID{Persistent: ^uint64(0), Volatile: ^uint64(0)}
	for _, test := range []struct {
		name    string
		dialect dialects.Dialect
		entries []advertisedInterface
		success bool
	}{
		{"SMB 3.1.1 signed query", dialects.SMB2_DIALECT_3_1_1, entries, true},
		{"SMB 3.0.2 signed query", dialects.SMB2_DIALECT_3_0_2, entries, true},
		{"SMB 2.1 query", dialects.SMB2_DIALECT_2_1_0, entries, false},
		{"no interface configuration", dialects.SMB2_DIALECT_3_1_1, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := server.Config{}
			setTestNetworkInterfaces(&config, test.entries)
			_, port := startServer(t, config)
			c, err := dial(t, port, test.dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			if !c.Session.SigningActive || c.Connection.Server.Capabilities.Has(capabilities.SMB2_GLOBAL_CAP_MULTI_CHANNEL) {
				t.Fatal("expected a signed session without the multichannel capability")
			}
			const total = 3 * recordLen
			capture := &interfaceQueryCapture{Transport: c.Transport}
			c.Transport = capture
			output, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, total)
			if !test.success {
				if err == nil || !strings.Contains(err.Error(), "NT_STATUS_NOT_SUPPORTED") {
					t.Fatalf("unsupported interface query returned %d bytes, %v", len(output), err)
				}
				return
			}
			if err != nil || len(output) != total {
				t.Fatalf("signed interface query returned %d bytes, %v, want %d", len(output), err, total)
			}
			if len(capture.response) != 112+total {
				t.Fatalf("interface IOCTL response has %d wire bytes", len(capture.response))
			}
			body := capture.response[64:112]
			if binary.LittleEndian.Uint32(body[24:28]) != 112 || binary.LittleEndian.Uint32(body[28:32]) != 0 ||
				binary.LittleEndian.Uint32(body[32:36]) != 112 || binary.LittleEndian.Uint32(body[36:40]) != total ||
				binary.LittleEndian.Uint64(body[40:48]) != 0 {
				t.Fatal("wrong offsets, lengths or flags in the interface IOCTL response")
			}
			for i, expected := range entries {
				raw := output[i*recordLen : (i+1)*recordLen]
				var next, capabilities uint32
				if i < len(entries)-1 {
					next = recordLen
				}
				if expected.rss {
					capabilities = 1
				}
				if binary.LittleEndian.Uint32(raw[:4]) != next || binary.LittleEndian.Uint32(raw[4:8]) != expected.index ||
					binary.LittleEndian.Uint32(raw[8:12]) != capabilities || binary.LittleEndian.Uint32(raw[12:16]) != 0 ||
					binary.LittleEndian.Uint64(raw[16:24]) != expected.speed || binary.BigEndian.Uint16(raw[26:28]) != 0 {
					t.Fatalf("invalid interface record header %d", i)
				}
				family := binary.LittleEndian.Uint16(raw[24:26])
				addressEnd := 48
				if expected.addr.Is4() {
					addressEnd = 32
					if family != 2 || netip.AddrFrom4([4]byte(raw[28:32])) != expected.addr {
						t.Fatalf("record %d has the wrong IPv4 socket address", i)
					}
				} else if family != 23 || binary.BigEndian.Uint32(raw[28:32]) != 0 || netip.AddrFrom16([16]byte(raw[32:48])) != expected.addr {
					t.Fatalf("record %d has the wrong IPv6 socket address", i)
				}
				if bytes.Count(raw[addressEnd:], []byte{0}) != recordLen-addressEnd {
					t.Fatalf("record %d did not zero reserved socket address fields", i)
				}
			}
			if records, err := c.QueryNetworkInterfaceInfo(); err != nil || len(records) != len(entries) {
				t.Fatalf("SMB client parsed %d interface records: %v", len(records), err)
			}
			if data, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, []byte{0x41}, true, total); err != nil || !bytes.Equal(data, output) {
				t.Fatalf("an unused input byte changed the interface query: %v", err)
			}
			for _, limit := range []uint32{0, recordLen, total - 1} {
				out, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, limit)
				if err == nil || !strings.Contains(err.Error(), "NT_STATUS_BUFFER_TOO_SMALL") || len(out) != 0 {
					t.Fatalf("short budget %d returned %d bytes, %v", limit, len(out), err)
				}
			}
			if data, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, 65537); err != nil || !bytes.Equal(data, output) {
				t.Fatalf("adequately charged multi-credit query was refused: %v", err)
			}
			if _, err := c.Ioctl(types.SMB2_FILEID{}, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, total); err == nil ||
				!strings.Contains(err.Error(), "NT_STATUS_INVALID_PARAMETER") {
				t.Fatalf("invalid FileId returned %v", err)
			}
			c.Session.SigningActive = false
			if _, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, total); err == nil ||
				!strings.Contains(err.Error(), "NT_STATUS_ACCESS_DENIED") {
				t.Fatalf("unsigned interface query returned %v", err)
			}
		})
	}
}

func TestSMB3NetworkInterfaceProtectionAndLimit(t *testing.T) {
	entries := []advertisedInterface{{7, netip.MustParseAddr("192.0.2.7"), 1000000000, false}}
	for _, test := range []struct {
		name        string
		maxIO       uint32
		errorStatus string
	}{
		{"encrypted query", 0, ""},
		{"negotiated transaction budget", 151, "NT_STATUS_BUFFER_TOO_SMALL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := server.Config{RequireEncryption: true, MaxReadSize: test.maxIO, MaxWriteSize: test.maxIO}
			setTestNetworkInterfaces(&config, entries)
			_, port := startServer(t, config)
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			if !c.Session.EncryptData {
				t.Fatal("interface test did not establish an encrypted session")
			}
			if test.errorStatus == "" {
				records, err := c.QueryNetworkInterfaceInfo()
				if err != nil || len(records) != 1 {
					t.Fatalf("encrypted interface query returned %d records: %v", len(records), err)
				}
				return
			}
			id := types.SMB2_FILEID{Persistent: ^uint64(0), Volatile: ^uint64(0)}
			data, err := c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, test.maxIO)
			if err == nil || !strings.Contains(err.Error(), test.errorStatus) || len(data) != 0 {
				t.Fatalf("an excessive interface response returned %d bytes: %v", len(data), err)
			}
			data, err = c.Ioctl(id, filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO, nil, true, test.maxIO+1)
			if err == nil || !strings.Contains(err.Error(), "NT_STATUS_INVALID_PARAMETER") || len(data) != 0 {
				t.Fatalf("an excessive IOCTL request budget returned %d bytes: %v", len(data), err)
			}
		})
	}
}

func TestSMB3NetworkInterfaceConfiguration(t *testing.T) {
	good := advertisedInterface{7, netip.MustParseAddr("192.0.2.7"), 1000000000, true}
	for _, test := range []struct {
		name string
		rows []advertisedInterface
	}{
		{"zero index", []advertisedInterface{{0, good.addr, good.speed, true}}},
		{"unspecified address", []advertisedInterface{{good.index, netip.IPv4Unspecified(), good.speed, true}}},
		{"multicast address", []advertisedInterface{{good.index, netip.MustParseAddr("224.0.0.1"), good.speed, true}}},
		{"scoped address", []advertisedInterface{{good.index, netip.MustParseAddr("fe80::7%eth0"), good.speed, true}}},
		{"duplicate address", []advertisedInterface{good, {8, good.addr, good.speed, true}}},
		{"inconsistent index metadata", []advertisedInterface{good, {good.index, netip.MustParseAddr("2001:db8::7"), good.speed, false}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := server.Config{}
			setTestNetworkInterfaces(&config, test.rows)
			srv, err := server.NewServer(config)
			if err == nil {
				_ = srv.Close()
				t.Fatal("accepted unusable listener interface metadata")
			}
		})
	}
}
