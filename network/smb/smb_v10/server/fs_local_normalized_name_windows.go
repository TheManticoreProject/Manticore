package server

import (
	"errors"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
)

func normalizedHostName(file *os.File) (string, error) {
	var initial [260]uint16
	buffer := initial[:]
	for range 2 {
		// Flags zero requests the normalized name with its DOS volume prefix.
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(file.Fd()), &buffer[0], uint32(len(buffer)), 0)
		runtime.KeepAlive(file)
		if err != nil {
			return "", translate(err)
		}
		if n < uint32(len(buffer)) {
			return windows.UTF16ToString(buffer[:n]), nil
		}
		if n > 32768 {
			break
		}
		buffer = make([]uint16, n)
	}
	return "", errors.ErrUnsupported
}
