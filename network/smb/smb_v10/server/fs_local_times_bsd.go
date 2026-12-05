//go:build darwin || freebsd || netbsd

package server

import (
	"os"
	"syscall"
	"time"
)

func applyHostFileTimes(info os.FileInfo, attr *FileAttr) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		attr.Accessed = time.Unix(stat.Atimespec.Unix()).UTC()
		attr.Changed = time.Unix(stat.Ctimespec.Unix()).UTC()
		if birth := stat.Birthtimespec; birth != (syscall.Timespec{}) {
			attr.Created = time.Unix(birth.Unix()).UTC()
		}
	}
}
