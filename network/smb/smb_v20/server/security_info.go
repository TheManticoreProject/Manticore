package server

import (
	"encoding/binary"
	"errors"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
)

const diskSecurityFields = smb1.OwnerSecurityInformation | smb1.GroupSecurityInformation |
	smb1.DaclSecurityInformation | smb1.SaclSecurityInformation | smb1.LabelSecurityInformation |
	smb1.AttributeSecurityInformation | smb1.ScopeSecurityInformation | smb1.BackupSecurityInformation

// queryDiskSecurity serves a complete self-relative descriptor or returns the
// required length so the client can retry (MS-SMB2 3.3.5.20.3).
func (c *Connection) queryDiskSecurity(open *Open, req *commands.QueryInfoRequest, resp *response) nt_status.NT_STATUS {
	provider, ok := open.fs().(smb1.DiskSecurityDescriptorProvider)
	if !ok {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	information := smb1.SecurityInformation(req.AdditionalInformation) & diskSecurityFields
	// The disk server has no grant for auditing or backup privileges.
	if information&(smb1.SaclSecurityInformation|smb1.BackupSecurityInformation) != 0 {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	const relativeHeaderSize = 20
	const selfRelative = 0x8000
	var descriptor []byte
	if information == 0 {
		descriptor = make([]byte, relativeHeaderSize)
		descriptor[0] = 1
		binary.LittleEndian.PutUint16(descriptor[2:4], selfRelative)
	} else {
		if status := open.require(fileflags.READ_CONTROL); !status.IsSuccess() {
			return status
		}
		var err error
		descriptor, err = provider.QuerySecurityDescriptor(open.file, information)
		if errors.Is(err, errors.ErrUnsupported) {
			return nt_status.NT_STATUS_NOT_SUPPORTED
		}
		if err != nil {
			return smb1.StatusForFSError(err)
		}
		if len(descriptor) < relativeHeaderSize || descriptor[0] != 1 ||
			binary.LittleEndian.Uint16(descriptor[2:4])&selfRelative == 0 {
			return nt_status.NT_STATUS_INTERNAL_ERROR
		}
	}
	if uint64(len(descriptor)) > uint64(req.OutputBufferLength) {
		answer := commands.NewErrorResponse(codes.SMB2_QUERY_INFO)
		if c.dialect == dialects.SMB2_DIALECT_3_1_1 {
			answer.ErrorContextCount = 1
			answer.ErrorData = binary.LittleEndian.AppendUint32(nil, 4)
			answer.ErrorData = binary.LittleEndian.AppendUint32(answer.ErrorData, 0)
		}
		answer.ErrorData = binary.LittleEndian.AppendUint32(answer.ErrorData, uint32(len(descriptor)))
		resp.command = answer
		return nt_status.NT_STATUS_BUFFER_TOO_SMALL
	}
	answer := commands.NewQueryInfoResponse()
	answer.OutputBuffer = descriptor
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}
