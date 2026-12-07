package server

import (
	"errors"
	"os"
	"runtime"
	"strconv"
)

func normalizedHostName(file *os.File) (string, error) {
	name, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10))
	runtime.KeepAlive(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.ErrUnsupported
	}
	return name, translate(err)
}
