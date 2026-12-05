//go:build aix || dragonfly || linux || openbsd || solaris

package server

import (
	"os"
	"syscall"
	"time"
)

func applyHostFileTimes(info os.FileInfo, attr *FileAttr) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		attr.Accessed = time.Unix(stat.Atim.Unix()).UTC()
		attr.Changed = time.Unix(stat.Ctim.Unix()).UTC()
	}
}
