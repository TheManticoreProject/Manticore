package server

import "encoding/binary"

// validQuotaQuery checks the SMB2_QUERY_QUOTA_INFO header and its SidBuffer.
func validQuotaQuery(input []byte) bool {
	const headerSize = 16
	if len(input) < headerSize {
		return false
	}
	listLength := uint64(binary.LittleEndian.Uint32(input[4:8]))
	buffer := input[headerSize:]
	if listLength != 0 {
		// MS-SMB2 3.3.5.20.4 says to ignore StartSid fields with a SID list.
		return listLength == uint64(len(buffer)) && validQuotaSIDList(buffer)
	}
	startLength := uint64(binary.LittleEndian.Uint32(input[8:12]))
	startOffset := uint64(binary.LittleEndian.Uint32(input[12:16]))
	if startLength == 0 {
		return startOffset == 0 && len(buffer) == 0
	}
	end := startOffset + startLength
	return end <= uint64(len(buffer)) && validQuotaSID(buffer[startOffset:end])
}

// validQuotaSIDList walks FILE_GET_QUOTA_INFORMATION records. A nonzero
// NextEntryOffset includes any padding after the packed SID.
func validQuotaSIDList(buffer []byte) bool {
	const entryHeaderSize = 8
	for len(buffer) >= entryHeaderSize {
		next := uint64(binary.LittleEndian.Uint32(buffer[:4]))
		sidEnd := entryHeaderSize + uint64(binary.LittleEndian.Uint32(buffer[4:8]))
		if sidEnd > uint64(len(buffer)) || !validQuotaSID(buffer[entryHeaderSize:sidEnd]) {
			return false
		}
		if next == 0 {
			// A terminal entry can also be followed by padding.
			return true
		}
		if next < sidEnd || next%4 != 0 || next >= uint64(len(buffer)) {
			return false
		}
		buffer = buffer[next:]
	}
	return false
}

func validQuotaSID(sid []byte) bool {
	// MS-DTYP 2.4.2.2 uses an eight-byte header and up to 15 subauthorities.
	return len(sid) >= 8 && sid[0] == 1 && sid[1] <= 15 && len(sid) == 8+4*int(sid[1])
}
