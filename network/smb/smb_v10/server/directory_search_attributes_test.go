package server

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/subcommands"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

func TestDirectorySearchHonorsAttributeMasks(t *testing.T) {
	fs, client := searchServer(t, "PLAIN.TXT", "HIDDEN.TXT", "SYSTEM.TXT", "BOTH.TXT", "READONLY.TXT")
	if err := fs.Mkdir("SUB"); err != nil {
		t.Fatal(err)
	}
	for name, attr := range map[string]FileAttr{
		"HIDDEN.TXT":   {Hidden: true},
		"SYSTEM.TXT":   {System: true},
		"BOTH.TXT":     {Hidden: true, System: true},
		"READONLY.TXT": {ReadOnly: true},
	} {
		if err := fs.SetAttr(name, attr, AttrMask{Hidden: true, System: true, ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("capability advertised for disk", func(t *testing.T) {
		tree := client.Connection.TreeConnectTable[client.Session.TreeID].(*commands.TreeConnectAndxResponse)
		if tree.OptionalSupport&0x0001 == 0 {
			t.Errorf("OptionalSupport = %#04x, want SMB_SUPPORT_SEARCH_BITS", tree.OptionalSupport)
		}
	})

	for _, tc := range []struct {
		name string
		mask uint16
		want []string
	}{
		{"ordinary files", 0x0000, []string{"PLAIN.TXT", "READONLY.TXT"}},
		{"include hidden", 0x0002, []string{"HIDDEN.TXT", "PLAIN.TXT", "READONLY.TXT"}},
		{"include system", 0x0004, []string{"PLAIN.TXT", "READONLY.TXT", "SYSTEM.TXT"}},
		{"include directories", 0x0010, []string{".", "..", "PLAIN.TXT", "READONLY.TXT", "SUB"}},
		{"require hidden and system", 0x0606, []string{"BOTH.TXT"}},
		{"require read-only", 0x0100, []string{"READONLY.TXT"}},
		{"require archives", 0x2016, []string{"BOTH.TXT", "HIDDEN.TXT", "PLAIN.TXT", "READONLY.TXT", "SYSTEM.TXT"}},
		{"require directories", 0x1010, []string{".", "..", "SUB"}},
		{"exclusive signifier does not imply inclusion", 0x1000, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parameters := make([]byte, 12)
			binary.LittleEndian.PutUint16(parameters[0:2], tc.mask)
			binary.LittleEndian.PutUint16(parameters[2:4], 20)
			binary.LittleEndian.PutUint16(parameters[4:6], 1)
			binary.LittleEndian.PutUint16(parameters[6:8], 0x0103) // SMB_FIND_FILE_NAMES_INFO
			parameters = append(parameters, []byte("\\*\x00")...)
			header, data, status := sendTrans2(t, client, subcommands.TRANS2_FIND_FIRST2, parameters, nil)
			if status != 0 {
				t.Fatalf("TRANS2_FIND_FIRST2 status = %#08x", status)
			}
			if len(header) < 6 {
				t.Fatalf("TRANS2_FIND_FIRST2 parameter length = %d", len(header))
			}
			resultCount := int(binary.LittleEndian.Uint16(header[2:4]))
			got := make([]string, 0, resultCount)
			for i := 0; i < resultCount; i++ {
				if len(data) < 12 {
					t.Fatalf("short FileNamesInformation entry %d", i)
				}
				offset := int(binary.LittleEndian.Uint32(data[0:4]))
				length := int(binary.LittleEndian.Uint32(data[8:12]))
				if length < 0 || length > len(data)-12 {
					t.Fatalf("invalid FileNameLength %d", length)
				}
				got = append(got, strings.TrimSuffix(string(data[12:12+length]), "\x00"))
				if i+1 < resultCount {
					if offset < 12+length || offset > len(data) {
						t.Fatalf("invalid NextEntryOffset %d", offset)
					}
					data = data[offset:]
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("mask %#04x returned %v, want %v", tc.mask, got, tc.want)
			}
		})
	}

	t.Run("legacy search", func(t *testing.T) {
		req := commands.NewSearchRequest()
		req.MaxCount = 20
		req.SearchAttributes.SetAttributes(0x0202)
		if err := req.FileName.SetString(`\*`); err != nil {
			t.Fatal(err)
		}
		status, body := sendLegacy(t, client, codes.SMB_COM_SEARCH, req)
		if status != 0 {
			t.Fatalf("SMB_COM_SEARCH status = %#08x", status)
		}
		entries := searchEntriesOf(t, body)
		if len(entries) != 1 || entries[0].FileName.GetString() != "HIDDEN.TXT" {
			t.Errorf("SMB_COM_SEARCH returned %d entries, want only HIDDEN.TXT", len(entries))
		}
	})

	t.Run("legacy find", func(t *testing.T) {
		req := commands.NewFindRequest()
		req.MaxCount = 20
		req.SearchAttributes.SetAttributes(0x0404)
		if err := req.FileName.SetString(`\*`); err != nil {
			t.Fatal(err)
		}
		status, body := sendLegacy(t, client, codes.SMB_COM_FIND, req)
		if status != 0 {
			t.Fatalf("SMB_COM_FIND status = %#08x", status)
		}
		reply := commands.NewFindResponse()
		if _, err := reply.Unmarshal(body); err != nil {
			t.Fatal(err)
		}
		entries := reply.DirectoryInformationData
		if len(entries) != 1 || entries[0].FileName.GetString() != "SYSTEM.TXT" {
			t.Errorf("SMB_COM_FIND returned %d entries, want only SYSTEM.TXT", len(entries))
		}
	})

	t.Run("legacy find unique", func(t *testing.T) {
		req := commands.NewFindUniqueRequest()
		req.MaxCount = 1
		req.SearchAttributes.SetAttributes(0x0100)
		if err := req.FileName.SetString(`\PLAIN.TXT`); err != nil {
			t.Fatal(err)
		}
		status, _ := sendLegacy(t, client, codes.SMB_COM_FIND_UNIQUE, req)
		if status != uint32(nt_status.NT_STATUS_NO_SUCH_FILE) {
			t.Errorf("SMB_COM_FIND_UNIQUE status = %#08x, want STATUS_NO_SUCH_FILE", status)
		}
	})
}
