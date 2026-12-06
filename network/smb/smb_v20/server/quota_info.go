package server

import (
	"encoding/binary"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/header"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/tcp"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

type quotaQuery struct {
	sidList, startSID         []byte
	returnSingle, restartScan bool
}

const quotaEntryHeaderSize = 40

// parseQuotaQuery checks the SMB2_QUERY_QUOTA_INFO header and its SidBuffer.
func parseQuotaQuery(input []byte) (quotaQuery, bool) {
	const headerSize = 16
	if len(input) < headerSize {
		return quotaQuery{}, false
	}
	query := quotaQuery{returnSingle: input[0] != 0}
	listLength := uint64(binary.LittleEndian.Uint32(input[4:8]))
	buffer := input[headerSize:]
	if listLength != 0 {
		// MS-SMB2 3.3.5.20.4 says to ignore StartSid fields with a SID list.
		if listLength != uint64(len(buffer)) {
			return quotaQuery{}, false
		}
		size := quotaSIDListSize(buffer)
		query.sidList = buffer[:size]
		return query, size != 0
	}
	startLength := uint64(binary.LittleEndian.Uint32(input[8:12]))
	startOffset := uint64(binary.LittleEndian.Uint32(input[12:16]))
	if startLength == 0 {
		query.restartScan = input[1] != 0
		return query, startOffset == 0 && len(buffer) == 0
	}
	end := startOffset + startLength
	if end > uint64(len(buffer)) {
		return quotaQuery{}, false
	}
	query.startSID = buffer[startOffset:end]
	return query, validQuotaSID(query.startSID)
}

// quotaSIDListSize walks FILE_GET_QUOTA_INFORMATION records and returns their
// size without terminal padding, or zero for an invalid list.
func quotaSIDListSize(buffer []byte) int {
	const entryHeaderSize = 8
	offset := 0
	for len(buffer) >= entryHeaderSize {
		next := uint64(binary.LittleEndian.Uint32(buffer[:4]))
		sidEnd := entryHeaderSize + uint64(binary.LittleEndian.Uint32(buffer[4:8]))
		if sidEnd > uint64(len(buffer)) || !validQuotaSID(buffer[entryHeaderSize:sidEnd]) {
			return 0
		}
		if next == 0 {
			// A terminal entry can also be followed by padding.
			return offset + int(sidEnd)
		}
		if next < sidEnd || next%4 != 0 || next >= uint64(len(buffer)) {
			return 0
		}
		buffer = buffer[next:]
		offset += int(next)
	}
	return 0
}

func validQuotaSID(sid []byte) bool {
	// MS-DTYP 2.4.2.2 uses an eight-byte header and up to 15 subauthorities.
	return len(sid) >= 8 && sid[0] == 1 && sid[1] <= 15 && len(sid) == 8+4*int(sid[1])
}

func (c *Connection) queryVolumeQuota(r *request, open *Open, req *commands.QueryInfoRequest, resp *response) nt_status.NT_STATUS {
	query, ok := parseQuotaQuery(req.Input)
	if !ok {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	provider, ok := open.fs().(smb1.VolumeQuotaProvider)
	if !ok {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	// Reserve room for the SMB2 header, fixed response, compound alignment and
	// optional transform header before allocating a Direct TCP payload.
	const maxQuotaOutput = tcp.MaxDirectTCPFrameLength - header.SMB2_HEADER_SIZE -
		(commands.QueryInfoResponseStructureSize - 1) - 7 - security.TransformHeaderSize
	size := req.OutputBufferLength
	if size > min(c.maxTransactSize, maxQuotaOutput) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_LARGE_MTU) &&
		max(uint64(len(req.Input)), uint64(size)) > uint64(max(r.header.CreditCharge, 1))*65536 {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if len(query.sidList) == 0 && len(query.startSID) == 0 && !open.quotaScanned {
		query.restartScan = true
	}
	output := make([]byte, size)
	n, status := provider.QueryVolumeQuota(open.file, query.sidList, query.startSID, query.returnSingle, query.restartScan, output)
	answer := commands.NewQueryInfoResponse()
	switch status {
	case nt_status.NT_STATUS_SUCCESS:
		if n < 0 || n > len(output) {
			return nt_status.NT_STATUS_INTERNAL_ERROR
		}
		size := trimQuotaOutput(output[:n], query.returnSingle)
		if size == 0 {
			return nt_status.NT_STATUS_INTERNAL_ERROR
		}
		answer.OutputBuffer = output[:size]
	case nt_status.NT_STATUS_NO_MORE_ENTRIES:
		const minQuotaRecord = quotaEntryHeaderSize + 8 // The shortest packed SID is eight bytes.
		if size < minQuotaRecord {
			return nt_status.NT_STATUS_BUFFER_TOO_SMALL
		}
		// MS-SMB2 3.3.5.20.4 specifies an empty QUERY_INFO response.
	default:
		return status
	}
	if len(query.sidList) == 0 {
		open.quotaScanned = true
	}
	resp.command = answer
	return status
}

// trimQuotaOutput checks the provider's FILE_QUOTA_INFORMATION records, clears
// the padding between records, and returns the length through the last SID.
func trimQuotaOutput(output []byte, single bool) int {
	offset := 0
	for len(output) >= quotaEntryHeaderSize {
		next := uint64(binary.LittleEndian.Uint32(output))
		sidEnd := quotaEntryHeaderSize + uint64(binary.LittleEndian.Uint32(output[4:8]))
		if sidEnd > uint64(len(output)) || !validQuotaSID(output[quotaEntryHeaderSize:sidEnd]) {
			return 0
		}
		if next == 0 {
			return offset + int(sidEnd)
		}
		if single || next < sidEnd || next%8 != 0 || next >= uint64(len(output)) {
			return 0
		}
		clear(output[sidEnd:next])
		output = output[next:]
		offset += int(next)
	}
	return 0
}
