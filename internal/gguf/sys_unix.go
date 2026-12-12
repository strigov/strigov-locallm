//go:build darwin || linux

package gguf

import (
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// O_NONBLOCK позволяет отказаться от FIFO ещё до чтения, не дожидаясь писателя.
func openShared(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("open: %w", UnwrapPath(err))
	}
	return f, nil
}

func IsReparse(fi fs.FileInfo) bool {
	return fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}
