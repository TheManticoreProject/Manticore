package server

import (
	"bytes"
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// QuerySecurityDescriptor queries the Windows ACL of the held object, even
// when another file has taken its former path.
func (fs *LocalFileSystem) QuerySecurityDescriptor(file File, information SecurityInformation) ([]byte, error) {
	local, ok := file.(*localFile)
	if !ok || local.fs != fs {
		return nil, errors.ErrUnsupported
	}
	handle := local.file
	if local.directory {
		handle = local.directoryHandle
	}
	if handle == nil {
		return nil, errors.ErrUnsupported
	}
	descriptor, err := windows.GetSecurityInfo(windows.Handle(handle.Fd()), windows.SE_FILE_OBJECT, windows.SECURITY_INFORMATION(information))
	runtime.KeepAlive(handle)
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return nil, errors.ErrUnsupported
	}
	if err != nil {
		return nil, translate(err)
	}
	return bytes.Clone(unsafe.Slice((*byte)(unsafe.Pointer(descriptor)), descriptor.Length())), nil
}
