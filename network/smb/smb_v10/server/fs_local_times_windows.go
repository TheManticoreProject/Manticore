package server

import (
	"os"
	"syscall"
	"time"

	msdtyp "github.com/TheManticoreProject/Manticore/windows/ms-dtyp"
)

func applyHostFileTimes(info os.FileInfo, attr *FileAttr) {
	if stat, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		attr.Created = hostFiletime(stat.CreationTime, attr.Created)
		attr.Accessed = hostFiletime(stat.LastAccessTime, attr.Accessed)
	}
}

func hostFiletime(native syscall.Filetime, fallback time.Time) time.Time {
	if native == (syscall.Filetime{}) {
		return fallback
	}
	ft := msdtyp.FILETIME{DwHighDateTime: native.HighDateTime, DwLowDateTime: native.LowDateTime}
	return ft.GetTime().UTC()
}
