//go:build !unix && !windows

package server

import "os"

func applyHostFileTimes(os.FileInfo, *FileAttr) {}
