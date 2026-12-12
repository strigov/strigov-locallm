//go:build darwin || linux

// Package hostfile защищает чужие файлы в служебных каталогах хоста (§6.2, П1).
package hostfile

import (
	"fmt"
	"os"
	"syscall"
)

// Info читает число жёстких ссылок без перехода по символьной ссылке, в том числе битой.
// Запись в каталоги, устройства и именованные каналы запрещена.
func Info(path string) (uint32, bool, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return 0, false, err
	}
	sym := st.Mode()&os.ModeSymlink != 0
	if !sym && !st.Mode().IsRegular() {
		return 0, false, fmt.Errorf("not a regular file: %q", path)
	}
	return uint32(st.Sys().(*syscall.Stat_t).Nlink), sym, nil
}
