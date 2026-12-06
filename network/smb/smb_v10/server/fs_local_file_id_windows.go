package server

import (
	"errors"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (fs *LocalFileSystem) fileIdentity(name string, entry os.FileInfo, file *os.File) (fileID, volumeID uint64) {
	if file == nil {
		if !entry.Mode().IsRegular() && !entry.IsDir() {
			// A directory listing describes the link itself. Opening it here
			// would identify the target instead.
			return ^uint64(0), 0
		}
		var err error
		file, err = fs.rootDir.Open(name)
		if err != nil {
			return ^uint64(0), 0
		}
		defer file.Close()
	}
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info)
	runtime.KeepAlive(file)
	if err != nil {
		return ^uint64(0), 0
	}
	return uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), uint64(info.VolumeSerialNumber)
}

// FileIDInformation queries the native FILE_ID_INFO on Windows. The open file
// handle keeps the identity stable across renames and hard links.
func (fs *LocalFileSystem) FileIDInformation(path string, file File) (uint64, [16]byte, error) {
	var fileID [16]byte
	local, ok := file.(*localFile)
	if !ok || local.fs != fs {
		return 0, fileID, errors.ErrUnsupported
	}
	handle := local.file
	if handle == nil {
		var err error
		handle, err = fs.rootDir.Open(rel(path))
		if err != nil {
			return 0, fileID, translate(err)
		}
		defer handle.Close()
	}

	// Windows requires FILE_ID_INFO to be aligned to 8 bytes. Uint64
	// guarantees the same alignment even when compiling Go for 386.
	var info struct {
		volumeSerial atomic.Uint64
		fileID       [16]byte
	}
	err := windows.GetFileInformationByHandleEx(windows.Handle(handle.Fd()), windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	runtime.KeepAlive(handle)
	switch err {
	case nil:
		return info.volumeSerial.Load(), info.fileID, nil
	case windows.ERROR_INVALID_FUNCTION, windows.ERROR_NOT_SUPPORTED, windows.ERROR_INVALID_PARAMETER:
		return 0, fileID, errors.ErrUnsupported
	default:
		return 0, fileID, translate(err)
	}
}
