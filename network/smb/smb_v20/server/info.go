package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/logger"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

// Information classes served that windows/filesystem has no structure for.
const (
	fileModeInformation         = 16
	fileAlignmentInformation    = 17
	fileAttributeTagInformation = 35
)

const fileCompressionInformationSize = 16

// volumeAttributes are the FileSystemAttributes claimed: case-preserved and
// Unicode names, nothing this server does not implement.
const volumeAttributes = 0x00000002 | 0x00000004

// infoOpen checks the file ID before the request type. Unknown types fail
// before any filesystem or named-pipe capability checks.
func (c *Connection) infoOpen(r *request, id types.SMB2_FILEID, infoType uint8) (*Open, nt_status.NT_STATUS) {
	open := c.lookupOpen(r, id)
	if open == nil {
		return nil, nt_status.NT_STATUS_FILE_CLOSED
	}
	switch infoType {
	case commands.SMB2_0_INFO_FILE, commands.SMB2_0_INFO_FILESYSTEM, commands.SMB2_0_INFO_SECURITY, commands.SMB2_0_INFO_QUOTA:
	default:
		return nil, nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if open.pipe != nil {
		return nil, nt_status.NT_STATUS_INVALID_DEVICE_REQUEST
	}
	r.fileID = open.fileID()
	return open, nt_status.NT_STATUS_SUCCESS
}

// queryInfo answers QUERY_INFO on disk opens.
func (c *Connection) queryInfo(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.QueryInfoRequest)
	open, status := c.infoOpen(r, req.FileId, req.InfoType)
	if !status.IsSuccess() {
		return status
	}
	// MS-SMB2 3.3.5.20 applies these limits before class-specific processing.
	if req.OutputBufferLength > c.maxTransactSize {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	payload := max(uint64(len(req.Input)), uint64(req.OutputBufferLength))
	if !c.hasPayloadCredits(r.header.CreditCharge, payload) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}

	var encoded []byte
	variable := false
	switch req.InfoType {
	case commands.SMB2_0_INFO_FILE:
		path, unlock, err := open.lockBackendPath()
		if err != nil {
			return smb1.StatusForFSError(err)
		}
		defer unlock()
		class := infoclass.FileInformationClass(req.FileInfoClass)
		if class == infoclass.FileNormalizedNameInformation {
			return c.queryNormalizedName(open, path, req.OutputBufferLength, resp)
		}
		if class == infoclass.FileCompressionInformation {
			if req.OutputBufferLength < fileCompressionInformationSize {
				return nt_status.NT_STATUS_INFO_LENGTH_MISMATCH
			}
			encoded, status = encodeFileCompressionInformation(open, path)
			break
		}
		if class == infoclass.FileIdInformation &&
			!slices.ContainsFunc(c.server.config.Dialects, security.IsSMB3) {
			return nt_status.NT_STATUS_NOT_SUPPORTED
		}
		var attr smb1.FileAttr
		if open.isDir {
			// A backend can represent a directory open without an OS handle.
			// Use the path tracked through SMB renames for directory metadata.
			attr, err = open.fs().Stat(path)
		} else {
			attr, err = open.file.Stat()
		}
		if err != nil {
			return smb1.StatusForFSError(err)
		}
		encoded, variable, status = c.encodeFileInfo(req.FileInfoClass, open, path, attr)
	case commands.SMB2_0_INFO_FILESYSTEM:
		class := infoclass.FsInformationClass(req.FileInfoClass)
		if class == infoclass.FileFsControlInformation || class == infoclass.FileFsObjectIdInformation {
			encoded, status = queryVolumeMetadata(open, class, req.OutputBufferLength)
			break
		}
		volume, err := open.fs().VolumeInfo()
		if err != nil {
			return smb1.StatusForFSError(err)
		}
		encoded, status = encodeVolumeInfo(req.FileInfoClass, volume)
	case commands.SMB2_0_INFO_SECURITY:
		return c.queryDiskSecurity(open, req, resp)
	case commands.SMB2_0_INFO_QUOTA:
		return queryVolumeQuota(open, req, resp)
	default:
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if !status.IsSuccess() {
		return status
	}

	// A fixed-size class that does not fit is refused; a variable one is cut.
	if uint64(len(encoded)) > uint64(req.OutputBufferLength) {
		if !variable {
			return nt_status.NT_STATUS_INFO_LENGTH_MISMATCH
		}
		encoded, status = encoded[:req.OutputBufferLength], nt_status.NT_STATUS_BUFFER_OVERFLOW
	}
	answer := commands.NewQueryInfoResponse()
	answer.OutputBuffer = encoded
	resp.command = answer
	return status
}

// encodeFileInfo renders a file information class, reporting whether its size
// depends on the file.
func (c *Connection) encodeFileInfo(class uint8, open *Open, path string, attr smb1.FileAttr) ([]byte, bool, nt_status.NT_STATUS) {
	var encoded []byte
	var err error
	variable := false
	switch infoclass.FileInformationClass(class) {
	case infoclass.FileBasicInformation:
		basic := basicInfo(attr)
		encoded, err = basic.Marshal()
	case infoclass.FileStandardInformation:
		standard := standardInfo(attr, c.server.openFiles.hasPendingOpen(open))
		encoded, err = standard.Marshal()
	case infoclass.FileInternalInformation:
		encoded = binary.LittleEndian.AppendUint64(nil, attr.FileID)
	case infoclass.FileIdInformation:
		wire, status := encodeFileIDInformation(open, path, attr.VolumeID)
		return wire, false, status
	case infoclass.FileEaInformation:
		encoded = make([]byte, 4)
	case infoclass.FileAccessInformation:
		encoded = binary.LittleEndian.AppendUint32(nil, open.access)
	case infoclass.FilePositionInformation:
		// Every READ and WRITE carries its offset: there is no file pointer.
		encoded = make([]byte, 8)
	case fileModeInformation, fileAlignmentInformation:
		encoded = make([]byte, 4)
	case infoclass.FileNetworkOpenInformation:
		info := filesystem.FileNetworkOpenInformation{
			CreationTime: filetime(attr.Created), LastAccessTime: filetime(attr.Accessed),
			LastWriteTime: filetime(attr.Modified), ChangeTime: filetime(attr.Changed),
			AllocationSize: attr.AllocationSize, EndOfFile: attr.Size, FileAttributes: attributesOf(attr),
		}
		encoded, err = info.Marshal()
	case fileAttributeTagInformation:
		encoded = binary.LittleEndian.AppendUint32(nil, attributesOf(attr))
		encoded = binary.LittleEndian.AppendUint32(encoded, 0)
	case infoclass.FileAllInformation:
		all := filesystem.FileAllInformation{
			Basic: basicInfo(attr), Standard: standardInfo(attr, c.server.openFiles.hasPendingOpen(open)),
			IndexNumber: int64(attr.FileID), AccessFlags: open.access,
			FileName: `\` + toWindowsPath(open.currentPath()),
		}
		encoded, err = all.Marshal()
		variable = true
	case infoclass.FileAlternateNameInformation:
		// The alternate name is the 8.3 short-name alias. This volume generates
		// no short names (its reported file system, exFAT, has none), so there is
		// no alias to return. Windows answers this class with the 8.3 name or,
		// when short-name generation is off, STATUS_OBJECT_NAME_NOT_FOUND; it
		// never returns the long name here. Returning the long name was a
		// fingerprint, so the no-short-name case is reported honestly.
		return nil, false, nt_status.NT_STATUS_OBJECT_NAME_NOT_FOUND
	case infoclass.FileNameInformation:
		// Read once: a rename on another connection can move the open between reads.
		name := `\` + toWindowsPath(open.currentPath())
		encodedName := utf16.EncodeUTF16LE(name)
		encoded = append(binary.LittleEndian.AppendUint32(nil, uint32(len(encodedName))), encodedName...)
		variable = true
	case infoclass.FileStreamInformation:
		variable = true
		if !attr.IsDir {
			// The unnamed data stream, the only one there is.
			stream := filesystem.FileStreamInformation{StreamSize: attr.Size, StreamAllocationSize: attr.AllocationSize, StreamName: "::$DATA"}
			encoded, err = stream.Marshal()
		}
	default:
		return nil, false, nt_status.NT_STATUS_INVALID_INFO_CLASS
	}
	if err != nil {
		return nil, false, nt_status.NT_STATUS_INTERNAL_ERROR
	}
	return encoded, variable, nt_status.NT_STATUS_SUCCESS
}

// encodeFileIDInformation uses a zero ID if the filesystem lacks 128-bit IDs.
// A provider can report an unavailable ID separately from a backend error.
func encodeFileIDInformation(open *Open, path string, volumeID uint64) ([]byte, nt_status.NT_STATUS) {
	var fileID [16]byte
	if provider, ok := open.fs().(smb1.FileIDInformationProvider); ok {
		nativeVolume, nativeID, err := provider.FileIDInformation(path, open.file)
		switch {
		case err == nil:
			volumeID, fileID = nativeVolume, nativeID
		case !errors.Is(err, errors.ErrUnsupported):
			return nil, smb1.StatusForFSError(err)
		}
	}
	encoded := make([]byte, 24)
	binary.LittleEndian.PutUint64(encoded[:8], volumeID)
	copy(encoded[8:], fileID[:])
	return encoded, nt_status.NT_STATUS_SUCCESS
}

func encodeFileCompressionInformation(open *Open, path string) ([]byte, nt_status.NT_STATUS) {
	provider, ok := open.fs().(smb1.FileCompressionInformationProvider)
	if !ok {
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	info, err := provider.FileCompressionInformation(path, open.file)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if err != nil {
		return nil, smb1.StatusForFSError(err)
	}
	clear(info.Reserved[:])
	encoded, err := info.Marshal()
	if err != nil {
		return nil, nt_status.NT_STATUS_INTERNAL_ERROR
	}
	return encoded, nt_status.NT_STATUS_SUCCESS
}

func (c *Connection) queryNormalizedName(open *Open, path string, outputLength uint32, resp *response) nt_status.NT_STATUS {
	// FILE_NAME_INFORMATION requires space for its fixed native structure,
	// even when the counted name itself is empty.
	if outputLength < 8 {
		return nt_status.NT_STATUS_INFO_LENGTH_MISMATCH
	}
	provider, ok := open.fs().(smb1.NormalizedNameProvider)
	if c.dialect != dialects.SMB2_DIALECT_3_1_1 || !ok {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	name, err := provider.NormalizedName(path, open.file)
	if errors.Is(err, errors.ErrUnsupported) {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if err != nil {
		return smb1.StatusForFSError(err)
	}
	// A provider must never return a host path or lexical traversal.
	if canonical, err := smb1.ResolvePath(name); err != nil || canonical != name {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	nameBytes := utf16.EncodeUTF16LE(toWindowsPath(name))
	encoded := append(binary.LittleEndian.AppendUint32(nil, uint32(len(nameBytes))), nameBytes...)
	status := nt_status.NT_STATUS_SUCCESS
	if uint64(len(encoded)) > uint64(outputLength) {
		limit := int(outputLength &^ 1)
		if last := binary.LittleEndian.Uint16(encoded[limit-2 : limit]); last >= 0xd800 && last <= 0xdbff {
			limit -= 2
		}
		encoded = encoded[:limit]
		status = nt_status.NT_STATUS_BUFFER_OVERFLOW
	}
	answer := commands.NewQueryInfoResponse()
	answer.OutputBuffer = encoded
	resp.command = answer
	return status
}

func queryVolumeMetadata(open *Open, class infoclass.FsInformationClass, outputLength uint32) ([]byte, nt_status.NT_STATUS) {
	const objectIDSize = 64
	size := uint32(objectIDSize)
	if class == infoclass.FileFsControlInformation {
		size = filesystem.FileFsControlInformationSize
	}
	if outputLength < size {
		return nil, nt_status.NT_STATUS_INFO_LENGTH_MISMATCH
	}
	provider, ok := open.fs().(smb1.VolumeMetadataProvider)
	if !ok {
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if class == infoclass.FileFsControlInformation {
		if status := open.require(fileflags.FILE_READ_DATA); !status.IsSuccess() {
			return nil, status
		}
	}
	record, status := provider.QueryVolumeMetadata(open.file, class)
	if status != nt_status.NT_STATUS_SUCCESS {
		return nil, status
	}
	if len(record) != int(size) {
		return nil, nt_status.NT_STATUS_INTERNAL_ERROR
	}
	if class == infoclass.FileFsControlInformation {
		record = bytes.Clone(record)
		clear(record[44:])
	}
	return record, nt_status.NT_STATUS_SUCCESS
}

// encodeVolumeInfo renders a file-system information class.
func encodeVolumeInfo(class uint8, volume smb1.VolumeInfo) ([]byte, nt_status.NT_STATUS) {
	sectors, sectorSize := max(volume.SectorsPerAllocationUnit, 1), max(volume.BytesPerSector, 512)
	unit := int64(sectors) * int64(sectorSize)

	var encoded []byte
	var err error
	switch infoclass.FsInformationClass(class) {
	case infoclass.FileFsVolumeInformation:
		info := filesystem.FileFsVolumeInformation{VolumeCreationTime: filetime(volume.CreationTime), VolumeSerialNumber: volume.SerialNumber, VolumeLabel: volume.Label}
		encoded, err = info.Marshal()
	case infoclass.FileFsSizeInformation:
		info := filesystem.FileFsSizeInformation{
			TotalAllocationUnits: volume.TotalBytes / unit, AvailableAllocationUnits: volume.FreeBytes / unit,
			SectorsPerAllocationUnit: sectors, BytesPerSector: sectorSize,
		}
		encoded, err = info.Marshal()
	case infoclass.FileFsFullSizeInformation:
		info := filesystem.FileFsFullSizeInformation{
			TotalAllocationUnits: volume.TotalBytes / unit, CallerAvailableAllocationUnits: volume.FreeBytes / unit,
			ActualAvailableAllocationUnits: volume.FreeBytes / unit, SectorsPerAllocationUnit: sectors, BytesPerSector: sectorSize,
		}
		encoded, err = info.Marshal()
	case infoclass.FileFsSectorSizeInformation:
		// The sector the volume reports, aligned at offset 0: nothing is known
		// of the device behind it.
		info := filesystem.FileFsSectorSizeInformation{
			LogicalBytesPerSector: sectorSize, PhysicalBytesPerSectorForAtomicity: sectorSize,
			PhysicalBytesPerSectorForPerformance: sectorSize, FileSystemEffectivePhysicalBytesPerSectorForAtomicity: sectorSize,
			Flags: filesystem.SSINFO_FLAGS_ALIGNED_DEVICE | filesystem.SSINFO_FLAGS_PARTITION_ALIGNED_ON_DEVICE,
		}
		encoded, err = info.Marshal()
	case infoclass.FileFsDeviceInformation:
		const fileDeviceDisk = 0x07
		info := filesystem.FileFsDeviceInformation{DeviceType: fileDeviceDisk}
		encoded, err = info.Marshal()
	case infoclass.FileFsAttributeInformation:
		name := volume.FileSystemName
		if name == "" {
			// exFAT, not NTFS: the claimed attribute set (case-preserving, Unicode,
			// no ACLs or streams) is what exFAT reports, and an NTFS name beside it
			// was a fingerprint. See serverFileSystemAttributes in the SMB1 server.
			name = "exFAT"
		}
		info := filesystem.FileFsAttributeInformation{
			FileSystemAttributes: volumeAttributes, MaximumComponentNameLength: smb1.MaxPathComponentLength, FileSystemName: name,
		}
		encoded, err = info.Marshal()
	default:
		return nil, nt_status.NT_STATUS_INVALID_INFO_CLASS
	}
	if err != nil {
		return nil, nt_status.NT_STATUS_INTERNAL_ERROR
	}
	return encoded, nt_status.NT_STATUS_SUCCESS
}

// setInfo answers SET_INFO for the file classes that change a file.
func (c *Connection) setInfo(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.SetInfoRequest)
	open, status := c.infoOpen(r, req.FileId, req.InfoType)
	if !status.IsSuccess() {
		return status
	}
	if req.InfoType != commands.SMB2_0_INFO_FILE {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if status := open.require(setInfoRights(req.FileInfoClass)); !status.IsSuccess() {
		return status
	}

	fs := open.fs()
	var err error
	switch infoclass.FileInformationClass(req.FileInfoClass) {
	case infoclass.FileBasicInformation:
		basic := filesystem.FileBasicInformation{}
		if basic.Unmarshal(req.Buffer) != nil {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
		path, unlock, pathErr := open.lockBackendPath()
		if pathErr != nil {
			return smb1.StatusForFSError(pathErr)
		}
		defer unlock()
		// A zero timestamp leaves that one alone.
		attr := smb1.FileAttr{
			Created: timeOf(basic.CreationTime), Accessed: timeOf(basic.LastAccessTime),
			Modified: timeOf(basic.LastWriteTime), Changed: timeOf(basic.ChangeTime),
			ReadOnly: basic.FileAttributes&fileflags.FILE_ATTRIBUTE_READONLY != 0,
		}
		err = fs.SetAttr(path, attr, smb1.AttrMask{
			ReadOnly: basic.FileAttributes != 0,
			Created:  !attr.Created.IsZero(), Accessed: !attr.Accessed.IsZero(),
			Modified: !attr.Modified.IsZero(), Changed: !attr.Changed.IsZero(),
		})
	case infoclass.FileEndOfFileInformation:
		eof := filesystem.FileEndOfFileInformation{}
		if eof.Unmarshal(req.Buffer) != nil || eof.EndOfFile < 0 || open.isDir {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
		c.server.oplocks.breakOthers(open)
		err = open.file.Truncate(eof.EndOfFile)
	case infoclass.FileAllocationInformation:
		// Reserving space is not changing the length, and nothing here tells them apart.
	case infoclass.FileDispositionInformation:
		disposition := filesystem.FileDispositionInformation{}
		if disposition.Unmarshal(req.Buffer) != nil {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
		if disposition.DeletePending {
			path, unlock, pathErr := open.lockBackendPath()
			if pathErr != nil {
				return smb1.StatusForFSError(pathErr)
			}
			defer unlock()
			if open.isDir {
				if entries, err := fs.ReadDir(path, ""); err == nil && len(entries) > 0 {
					return nt_status.NT_STATUS_DIRECTORY_NOT_EMPTY
				}
			} else if attr, err := fs.Stat(path); err == nil && attr.ReadOnly {
				// [MS-FSA] section 2.1.5.15.3 forbids deleting read-only files.
				return smb1.StatusForFSError(smb1.ErrCannotDelete)
			}
		}
		c.server.oplocks.breakOthers(open)
		open.deleteOnClose = disposition.DeletePending
	case infoclass.FileRenameInformation:
		rename := filesystem.FileRenameInformation{}
		if rename.Unmarshal(req.Buffer) != nil || rename.RootDirectory != 0 {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
		target, perr := smb1.ResolvePath(rename.FileName)
		if perr != nil {
			return nt_status.NT_STATUS_OBJECT_NAME_INVALID
		}
		c.server.oplocks.breakOthers(open)
		c.server.renameDeleteMutex.Lock()
		defer c.server.renameDeleteMutex.Unlock()
		scope := open.tree.namespace()
		scope.pathMutex.Lock()
		defer scope.pathMutex.Unlock()
		sourceEntry := open.link.key.path
		source, pathErr := open.tree.relativeNamespacePath(sourceEntry)
		if pathErr != nil {
			return smb1.StatusForFSError(pathErr)
		}
		targetSpelling, targetEntry, pathErr := open.tree.namespacePaths(target)
		if pathErr != nil {
			return smb1.StatusForFSError(pathErr)
		}
		if c.server.openFiles.hasPendingEntry(scope, open.spelling, sourceEntry, false) {
			return nt_status.NT_STATUS_ACCESS_DENIED
		}
		destination, destinationEntry := targetSpelling, targetEntry
		if !rename.ReplaceIfExists {
			destination = targetSpelling[:max(strings.LastIndexByte(targetSpelling, '/'), 0)]
			destinationEntry = targetEntry[:max(strings.LastIndexByte(targetEntry, '/'), 0)]
		}
		if c.server.openFiles.hasPendingEntry(scope, destination, destinationEntry, true) {
			return nt_status.NT_STATUS_DELETE_PENDING
		}
		// Replacing a file another open still holds is refused ([MS-FSA]
		// 2.1.5.15.12; [MS-FSCC] 2.4.42: "the target file was open and
		// ReplaceIfExists is nonzero"). Replacing it anyway would leave those
		// opens naming the renamed file, and their delete-on-close would delete it.
		if rename.ReplaceIfExists && open.spelling != targetSpelling && c.server.openFiles.holdsAt(scope, targetSpelling) {
			return nt_status.NT_STATUS_ACCESS_DENIED
		}
		if err = fs.Rename(source, target, rename.ReplaceIfExists); err == nil {
			// Every open of the file, or of anything beneath a renamed directory,
			// moves with it, on whichever connection it was opened.
			c.server.renameOpens(scope, open.spelling, targetSpelling, sourceEntry, targetEntry)
		}
	default:
		return nt_status.NT_STATUS_INVALID_INFO_CLASS
	}
	if err != nil {
		return smb1.StatusForFSError(err)
	}
	resp.command = commands.NewSetInfoResponse()
	return nt_status.NT_STATUS_SUCCESS
}

// setInfoRights are the rights a SET_INFO class needs ([MS-SMB2] 3.3.5.21.1).
func setInfoRights(class uint8) uint32 {
	switch infoclass.FileInformationClass(class) {
	case infoclass.FileBasicInformation:
		return fileflags.FILE_WRITE_ATTRIBUTES
	case infoclass.FileDispositionInformation, infoclass.FileRenameInformation:
		return fileflags.DELETE
	}
	return fileflags.FILE_WRITE_DATA
}

// search is the state of a directory enumeration on an open.
type search struct {
	entries []smb1.DirEntry
	next    int
}

// queryDirectory answers QUERY_DIRECTORY (MS-SMB2 3.3.5.18).
func (c *Connection) queryDirectory(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.QueryDirectoryRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}
	if !open.isDir {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if status := open.require(fileflags.FILE_LIST_DIRECTORY); !status.IsSuccess() {
		return status
	}
	if !supportedDirectoryClass(req.FileInformationClass) {
		return nt_status.NT_STATUS_INVALID_INFO_CLASS
	}
	path, unlock, err := open.lockBackendPath()
	if err != nil {
		return smb1.StatusForFSError(err)
	}
	defer unlock()

	restart := req.Flags&(commands.SMB2_RESTART_SCANS|commands.SMB2_REOPEN) != 0
	if open.search == nil || restart {
		entries, err := open.fs().ReadDir(path, req.FileName)
		if err != nil {
			return smb1.StatusForFSError(err)
		}
		// Prepend the "." and ".." entries Windows lists for every directory,
		// including the share root, matching what the SMB1 server already does.
		// They are kept only when they match the search pattern, as the backend
		// filters real entries, so a specific-name query still gets just its match
		// (or none). A wildcard query of an otherwise empty directory therefore
		// lists "." and "..", as Windows does, rather than STATUS_NO_SUCH_FILE.
		var dots []smb1.DirEntry
		for _, dot := range smb1.SynthesizeDotEntries(open.fs(), path) {
			if smb1.MatchPattern(req.FileName, dot.Attr.Name) {
				dots = append(dots, dot)
			}
		}
		entries = append(dots, entries...)
		if len(entries) == 0 {
			return nt_status.NT_STATUS_NO_SUCH_FILE
		}
		open.search = &search{entries: entries}
	}
	s := open.search
	if s.next >= len(s.entries) {
		return nt_status.NT_STATUS_NO_MORE_FILES
	}

	// Entries are 8-byte aligned and chained; the last one ends the buffer.
	var output []byte
	last := 0
	for s.next < len(s.entries) {
		entry := encodeDirectoryEntry(req.FileInformationClass, s.entries[s.next].Attr)
		start := (len(output) + 7) &^ 7
		if start+len(entry) > int(req.OutputBufferLength) {
			break
		}
		if len(output) > 0 {
			binary.LittleEndian.PutUint32(output[last:], uint32(start-last))
		}
		output = append(output, make([]byte, start-len(output))...)
		output = append(output, entry...)
		last = start
		s.next++
		if req.Flags&commands.SMB2_RETURN_SINGLE_ENTRY != 0 {
			break
		}
	}
	if len(output) == 0 {
		return nt_status.NT_STATUS_INFO_LENGTH_MISMATCH
	}

	logger.Debugf("SMB2 server: %s listed %q (pattern %q, flags 0x%02x): %d of %d entries sent",
		c.remote, open.currentPath(), req.FileName, req.Flags, s.next, len(s.entries))
	answer := commands.NewQueryDirectoryResponse()
	answer.OutputBuffer = output
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}

// supportedDirectoryClass reports whether a listing can be returned in a class.
func supportedDirectoryClass(class uint8) bool {
	switch infoclass.FileInformationClass(class) {
	case infoclass.FileDirectoryInformation, infoclass.FileFullDirectoryInformation,
		infoclass.FileBothDirectoryInformation, infoclass.FileNamesInformation,
		infoclass.FileIdBothDirectoryInformation, infoclass.FileIdFullDirectoryInformation,
		infoclass.FileIdExtdDirectoryInformation:
		return true
	}
	return false
}

// encodeDirectoryEntry renders one listing entry, its NextEntryOffset zero.
func encodeDirectoryEntry(class uint8, attr smb1.FileAttr) []byte {
	attr = attr.ForDirectoryListing()
	created, accessed, modified, changed := filetime(attr.Created), filetime(attr.Accessed), filetime(attr.Modified), filetime(attr.Changed)
	attributes := attributesOf(attr)
	id := attr.FileID

	var entry interface{ Marshal() ([]byte, error) }
	switch infoclass.FileInformationClass(class) {
	case infoclass.FileDirectoryInformation:
		entry = &filesystem.FileDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileName: attr.Name,
		}
	case infoclass.FileIdExtdDirectoryInformation:
		// The 64-bit index, zero-extended to the 128-bit FileId.
		extd := &filesystem.FileIdExtdDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileName: attr.Name,
		}
		binary.LittleEndian.PutUint64(extd.FileId[:8], id)
		if id == ^uint64(0) {
			// MS-FSCC 2.1.10 reserves the full 128-bit all-ones value.
			binary.LittleEndian.PutUint64(extd.FileId[8:], id)
		}
		entry = extd
	case infoclass.FileFullDirectoryInformation:
		entry = &filesystem.FileFullDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileName: attr.Name,
		}
	case infoclass.FileIdFullDirectoryInformation:
		entry = &filesystem.FileIdFullDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileId: id, FileName: attr.Name,
		}
	case infoclass.FileBothDirectoryInformation:
		entry = &filesystem.FileBothDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileName: attr.Name,
		}
	case infoclass.FileIdBothDirectoryInformation:
		entry = &filesystem.FileIdBothDirectoryInformation{
			CreationTime: created, LastAccessTime: accessed, LastWriteTime: modified, ChangeTime: changed,
			EndOfFile: attr.Size, AllocationSize: attr.AllocationSize, FileAttributes: attributes, FileId: id, FileName: attr.Name,
		}
	default:
		entry = &filesystem.FileNamesInformation{FileName: attr.Name}
	}
	encoded, _ := entry.Marshal()
	return encoded
}

func basicInfo(attr smb1.FileAttr) filesystem.FileBasicInformation {
	return filesystem.FileBasicInformation{
		CreationTime: filetime(attr.Created), LastAccessTime: filetime(attr.Accessed),
		LastWriteTime: filetime(attr.Modified), ChangeTime: filetime(attr.Changed), FileAttributes: attributesOf(attr),
	}
}

func standardInfo(attr smb1.FileAttr, deletePending bool) filesystem.FileStandardInformation {
	return filesystem.FileStandardInformation{
		AllocationSize: attr.AllocationSize, EndOfFile: attr.Size, NumberOfLinks: 1,
		DeletePending: deletePending, Directory: attr.IsDir,
	}
}

// attributesOf renders an entry as FILE_ATTRIBUTE bits. A regular file carries
// ARCHIVE, as on Windows, so NORMAL (valid only alone) is never needed.
func attributesOf(attr smb1.FileAttr) uint32 {
	attributes := fileflags.FILE_ATTRIBUTE_ARCHIVE
	if attr.IsDir {
		attributes = fileflags.FILE_ATTRIBUTE_DIRECTORY
	}
	if attr.ReadOnly {
		attributes |= fileflags.FILE_ATTRIBUTE_READONLY
	}
	return attributes
}

// unixEpochAsFiletime is 1970-01-01 in 100ns intervals since 1601-01-01.
const unixEpochAsFiletime = 116444736000000000

// filetime renders a time as a FILETIME; the zero time renders as zero.
func filetime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.UnixNano()/100 + unixEpochAsFiletime)
}

// timeOf converts a FILETIME; zero and the "leave alone" values give the zero time.
func timeOf(ft uint64) time.Time {
	if ft == 0 || ft == ^uint64(0) || ft < unixEpochAsFiletime {
		return time.Time{}
	}
	return time.Unix(0, int64(ft-unixEpochAsFiletime)*100).UTC()
}

func toWindowsPath(path string) string {
	return strings.ReplaceAll(path, "/", `\`)
}

func joinPath(directory, name string) string {
	if directory == "" {
		return name
	}
	return directory + "/" + name
}
