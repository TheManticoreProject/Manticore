package server

import (
	"os"
	"runtime"
	"syscall"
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
