package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/winacl/securitydescriptor"
)

const basicSecurityFields = smb1.OwnerSecurityInformation | smb1.GroupSecurityInformation | smb1.DaclSecurityInformation

type diskSecurityTestFS struct {
	smb1.FileSystem
	record []byte
	err    error
}

func (fs diskSecurityTestFS) QuerySecurityDescriptor(file smb1.File, information smb1.SecurityInformation) ([]byte, error) {
	if file == nil {
		return nil, smb1.ErrNotFound
	}
	if fs.err != nil {
		return nil, fs.err
	}
	switch information {
	case basicSecurityFields, 0x10, 0x20, 0x40, smb1.SaclSecurityInformation, 0x00010000:
	default:
		return nil, smb1.ErrAccessDenied
	}
	if fs.record != nil {
		return fs.record, nil
	}
	return smb1.NewReflectiveSecurityProvider(false).SecurityDescriptor("hello.txt", information)
}

type securityReplyRecorder struct {
	transport.Transport
	frame []byte
}

func (r *securityReplyRecorder) Receive() ([]byte, error) {
	frame, err := r.Transport.Receive()
	r.frame = bytes.Clone(frame)
	return frame, err
}

func securityQueryReply(t *testing.T, c *client.Client, file types.SMB2_FILEID, mask smb1.SecurityInformation, size uint32) *message.Message {
	t.Helper()
	req := commands.NewQueryInfoRequest()
	req.InfoType = commands.SMB2_0_INFO_SECURITY
	req.AdditionalInformation = uint32(mask)
	req.OutputBufferLength = size
	req.FileId = file
	replies, err := c.SendUnrelatedCompound([]*message.Message{c.NewRequest(req), c.NewRequest(commands.NewEchoRequest())})
	if err != nil {
		t.Fatal(err)
	}
	return replies[0]
}

func checkSecurityReply(t *testing.T, msg *message.Message, status nt_status.NT_STATUS, want []byte) {
	t.Helper()
	if got := msg.Header.Status; got != uint32(status) {
		t.Errorf("security query status %#08x, want %s", got, status)
		return
	}
	if status == nt_status.NT_STATUS_SUCCESS {
		response, ok := msg.Command.(*commands.QueryInfoResponse)
		if !ok {
			t.Fatalf("security query response has type %T", msg.Command)
		}
		if !bytes.Equal(response.OutputBuffer, want) {
			t.Errorf("security descriptor = %x, want %x", response.OutputBuffer, want)
		}
	}
}

func TestDiskSecurityQuery(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	want, err := smb1.NewReflectiveSecurityProvider(false).SecurityDescriptor("hello.txt", basicSecurityFields)
	if err != nil {
		t.Fatal(err)
	}
	empty := make([]byte, 20)
	empty[0], empty[3] = 1, 0x80
	for _, test := range []struct {
		name   string
		fs     smb1.FileSystem
		access uint32
		mask   smb1.SecurityInformation
		status nt_status.NT_STATUS
		want   []byte
	}{
		{"owner group DACL", diskSecurityTestFS{FileSystem: memory}, fileflags.READ_CONTROL, basicSecurityFields, nt_status.NT_STATUS_SUCCESS, want},
		{"ignore undefined flags", diskSecurityTestFS{FileSystem: memory}, fileflags.GENERIC_READ, basicSecurityFields | 0x80000000, nt_status.NT_STATUS_SUCCESS, want},
		{"empty descriptor", diskSecurityTestFS{FileSystem: memory}, fileflags.FILE_READ_ATTRIBUTES, 0x80000000, nt_status.NT_STATUS_SUCCESS, empty},
		{"READ_CONTROL required", diskSecurityTestFS{FileSystem: memory}, fileflags.FILE_READ_ATTRIBUTES, basicSecurityFields, nt_status.NT_STATUS_ACCESS_DENIED, nil},
		{"label requires READ_CONTROL", diskSecurityTestFS{FileSystem: memory}, fileflags.FILE_READ_ATTRIBUTES, 0x10, nt_status.NT_STATUS_ACCESS_DENIED, nil},
		{"attribute with READ_CONTROL", diskSecurityTestFS{FileSystem: memory, record: empty}, fileflags.READ_CONTROL, 0x20, nt_status.NT_STATUS_SUCCESS, empty},
		{"scope with READ_CONTROL", diskSecurityTestFS{FileSystem: memory, record: empty}, fileflags.READ_CONTROL, 0x40, nt_status.NT_STATUS_SUCCESS, empty},
		{"SACL privilege not granted", diskSecurityTestFS{FileSystem: memory, record: empty}, fileflags.READ_CONTROL | 0x01000000, smb1.SaclSecurityInformation, nt_status.NT_STATUS_ACCESS_DENIED, nil},
		{"backup privilege not granted", diskSecurityTestFS{FileSystem: memory, record: empty}, fileflags.GENERIC_ALL, 0x00010000, nt_status.NT_STATUS_ACCESS_DENIED, nil},
		{"backing error", diskSecurityTestFS{FileSystem: memory, err: smb1.ErrNotFound}, fileflags.READ_CONTROL, basicSecurityFields, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND, nil},
		{"absolute provider descriptor", diskSecurityTestFS{FileSystem: memory, record: append([]byte{1}, make([]byte, 19)...)},
			fileflags.READ_CONTROL, basicSecurityFields, nt_status.NT_STATUS_INTERNAL_ERROR, nil},
		{"no backing support", memory, fileflags.READ_CONTROL, basicSecurityFields, nt_status.NT_STATUS_NOT_SUPPORTED, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: test.fs})
			c, err := dial(t, port, dialects.SMB2_DIALECT_3_1_1, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", test.access, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			checkSecurityReply(t, securityQueryReply(t, c, file, test.mask, 4096), test.status, test.want)
		})
	}
}

func TestDiskSecurityQueryRequiredLength(t *testing.T) {
	memory := smb1.NewMemoryFileSystem("FILES")
	if err := memory.AddFile("hello.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	want, err := smb1.NewReflectiveSecurityProvider(false).SecurityDescriptor("hello.txt", basicSecurityFields)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialect := range []dialects.Dialect{dialects.SMB2_DIALECT_3_0_2, dialects.SMB2_DIALECT_3_1_1} {
		t.Run(dialect.String(), func(t *testing.T) {
			backend := diskSecurityTestFS{FileSystem: memory}
			port := serveTestShare(t, server.Config{RequireSigning: true}, &server.Share{Name: "files", FS: backend})
			c, err := dial(t, port, dialect, "Passw0rd!")
			if err != nil {
				t.Fatal(err)
			}
			file, err := c.CreateFile("hello.txt", fileflags.READ_CONTROL, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			recorder := &securityReplyRecorder{Transport: c.Transport}
			c.Transport = recorder
			for _, length := range []uint32{0, uint32(len(want) - 1)} {
				msg := securityQueryReply(t, c, file, basicSecurityFields, length)
				checkSecurityReply(t, msg, nt_status.NT_STATUS_BUFFER_TOO_SMALL, nil)
				if msg.Header.Status != uint32(nt_status.NT_STATUS_BUFFER_TOO_SMALL) {
					continue
				}
				errBody := commands.NewErrorResponse(codes.SMB2_QUERY_INFO)
				if _, err := errBody.Unmarshal(recorder.frame[header.SMB2_HEADER_SIZE:]); err != nil {
					t.Fatal(err)
				}
				if dialect == dialects.SMB2_DIALECT_3_1_1 {
					wantError := binary.LittleEndian.AppendUint32(nil, 4)
					wantError = binary.LittleEndian.AppendUint32(wantError, 0)
					wantError = binary.LittleEndian.AppendUint32(wantError, uint32(len(want)))
					if errBody.ErrorContextCount != 1 || !bytes.Equal(errBody.ErrorData, wantError) {
						t.Errorf("SMB 3.1.1 length error = %d contexts %x, want one context %x", errBody.ErrorContextCount, errBody.ErrorData, wantError)
					}
				} else {
					wantError := binary.LittleEndian.AppendUint32(nil, uint32(len(want)))
					if errBody.ErrorContextCount != 0 || !bytes.Equal(errBody.ErrorData, wantError) {
						t.Errorf("legacy length error = %d contexts %x, want zero contexts %x", errBody.ErrorContextCount, errBody.ErrorData, wantError)
					}
				}
			}
			checkSecurityReply(t, securityQueryReply(t, c, file, basicSecurityFields, uint32(len(want))), nt_status.NT_STATUS_SUCCESS, want)
		})
	}
}

func TestWindowsDiskSecurityQuery(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses a Windows security descriptor provider")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	local, err := newLocalFS(t, root, "FILES")
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := any(local).(interface {
		QuerySecurityDescriptor(smb1.File, smb1.SecurityInformation) ([]byte, error)
	})
	if !ok {
		t.Fatal("Windows local filesystem lacks its descriptor provider")
	}
	c := startMaximalAccessShare(t, local, false)
	for _, path := range []string{"", "hello.txt"} {
		t.Run(path, func(t *testing.T) {
			host, err := local.Open(path, smb1.OpenFlags{Read: true})
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			want, err := provider.QuerySecurityDescriptor(host, basicSecurityFields)
			if err != nil {
				t.Fatal(err)
			}
			var descriptor securitydescriptor.NtSecurityDescriptor
			if _, err := descriptor.Unmarshal(want); err != nil {
				t.Fatalf("unmarshal Windows descriptor: %v", err)
			}
			file, err := c.CreateFile(path, fileflags.READ_CONTROL, fileflags.FILE_SHARE_READ, fileflags.FILE_OPEN, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseFile(file)
			checkSecurityReply(t, securityQueryReply(t, c, file, basicSecurityFields, 4096), nt_status.NT_STATUS_SUCCESS, want)
		})
	}
}
