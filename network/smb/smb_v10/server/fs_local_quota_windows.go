package server

import (
	"bytes"
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"golang.org/x/sys/windows"
)

var ntQueryQuotaInformationFile = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryQuotaInformationFile")

// QueryVolumeQuota uses the held Windows file or directory handle. Windows
// keeps its enumeration position on that handle.
func (fs *LocalFileSystem) QueryVolumeQuota(file File, sidList, startSID []byte, returnSingle, restartScan bool, output []byte) (int, nt_status.NT_STATUS) {
	local, ok := file.(*localFile)
	if !ok || local.fs != fs {
		return 0, nt_status.NT_STATUS_NOT_SUPPORTED
	}
	handle := local.file
	if local.directory {
		handle = local.directoryHandle
	}
	if handle == nil || ntQueryQuotaInformationFile.Find() != nil {
		return 0, nt_status.NT_STATUS_NOT_SUPPORTED
	}

	// A start SID can be at an arbitrary byte offset in the SMB request.
	// Copy it into storage aligned for the native PSID argument.
	var alignedSID [17]uint32 // 8-byte SID header plus fifteen subauthorities.
	if len(startSID) != 0 {
		sid := unsafe.Slice((*byte)(unsafe.Pointer(&alignedSID)), 68)
		if len(startSID) > len(sid) {
			return 0, nt_status.NT_STATUS_INVALID_PARAMETER
		}
		copy(sid, startSID)
		startSID = sid[:len(startSID)]
	}
	if uintptr(unsafe.Pointer(unsafe.SliceData(sidList)))%4 != 0 {
		sidList = bytes.Clone(sidList)
	}
	// The output is normally a Go allocation. Also support a caller passing an
	// unaligned subslice, including on 386 where uint64 alone is four-aligned.
	nativeOutput := output
	if len(output) == 0 {
		// Let the volume report an unsupported operation even when the caller
		// supplied no output space. One byte cannot fit or consume a record.
		var scratch struct {
			_    [0]atomic.Uint64
			data [1]byte
		}
		nativeOutput = scratch.data[:]
	}
	if uintptr(unsafe.Pointer(unsafe.SliceData(nativeOutput)))%8 != 0 {
		words := make([]atomic.Uint64, (len(output)+7)/8)
		nativeOutput = unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(words))), len(output))
	}
	var single, restart uintptr
	if returnSingle {
		single = 1
	}
	if restartScan {
		restart = 1
	}
	var ioStatus windows.IO_STATUS_BLOCK
	result, _, _ := ntQueryQuotaInformationFile.Call(handle.Fd(), uintptr(unsafe.Pointer(&ioStatus)),
		uintptr(unsafe.Pointer(unsafe.SliceData(nativeOutput))), uintptr(len(nativeOutput)), single,
		uintptr(unsafe.Pointer(unsafe.SliceData(sidList))), uintptr(len(sidList)),
		uintptr(unsafe.Pointer(unsafe.SliceData(startSID))), restart)
	runtime.KeepAlive(handle)
	status := nt_status.NT_STATUS(result)
	switch status {
	case nt_status.NT_STATUS_SUCCESS:
		if ioStatus.Information > uintptr(len(output)) {
			return 0, nt_status.NT_STATUS_INTERNAL_ERROR
		}
		n := int(ioStatus.Information)
		copy(output[:n], nativeOutput[:n])
		return n, status
	case nt_status.NT_STATUS_INVALID_DEVICE_REQUEST, nt_status.NT_STATUS_NOT_IMPLEMENTED:
		return 0, nt_status.NT_STATUS_NOT_SUPPORTED
	case nt_status.NT_STATUS_BUFFER_OVERFLOW:
		// Native partial records cannot be sent in a quota response.
		return 0, nt_status.NT_STATUS_BUFFER_TOO_SMALL
	default:
		return 0, status
	}
}
