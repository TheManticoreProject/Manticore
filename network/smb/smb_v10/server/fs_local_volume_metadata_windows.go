package server

import (
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
	"golang.org/x/sys/windows"
)

var ntQueryVolumeInformationFile = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryVolumeInformationFile")

// QueryVolumeMetadata uses the volume of the held file, which can differ from
// the share root's volume when the share contains a mount point.
func (fs *LocalFileSystem) QueryVolumeMetadata(file File, class infoclass.FsInformationClass) ([]byte, nt_status.NT_STATUS) {
	switch class {
	case infoclass.FileFsControlInformation, infoclass.FileFsObjectIdInformation:
	default:
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	local, ok := file.(*localFile)
	if !ok || local.fs != fs {
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	handle := local.file
	if local.directory {
		handle = local.directoryHandle
	}
	if handle == nil || ntQueryVolumeInformationFile.Find() != nil {
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	}

	// Native volume control information requires eight-byte alignment. The
	// zero-length field gives the buffer that alignment on amd64 and 386.
	var native struct {
		_    [0]atomic.Uint64
		data [64]byte
	}
	var ioStatus windows.IO_STATUS_BLOCK
	// Local files and directories use synchronous Windows handles.
	result, _, _ := ntQueryVolumeInformationFile.Call(handle.Fd(), uintptr(unsafe.Pointer(&ioStatus)),
		uintptr(unsafe.Pointer(&native.data[0])), uintptr(len(native.data)), uintptr(class))
	runtime.KeepAlive(handle)
	status := nt_status.NT_STATUS(result)
	switch status {
	case nt_status.NT_STATUS_SUCCESS:
		size := ioStatus.Information
		if size > uintptr(len(native.data)) {
			return nil, nt_status.NT_STATUS_INTERNAL_ERROR
		}
		if class == infoclass.FileFsControlInformation && size == filesystem.FileFsControlInformationSize-4 {
			// Some stores omit the trailing padding in their native count.
			clear(native.data[size:filesystem.FileFsControlInformationSize])
			size = filesystem.FileFsControlInformationSize
		}
		return native.data[:size], status
	case nt_status.NT_STATUS_INVALID_INFO_CLASS, nt_status.NT_STATUS_INVALID_PARAMETER,
		nt_status.NT_STATUS_INVALID_DEVICE_REQUEST, nt_status.NT_STATUS_NOT_IMPLEMENTED:
		return nil, nt_status.NT_STATUS_NOT_SUPPORTED
	default:
		return nil, status
	}
}
