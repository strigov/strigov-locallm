package config

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Canonical возвращает путь из ядра с регистром и написанием имени на диске.
// На macOS возможны как обычные, так и чувствительные к регистру тома APFS.
func Canonical(path string) (string, error) {
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	defer unix.Close(fd)
	// F_GETPATH записывает до MAXPATHLEN байт. FcntlInt принимает адрес как
	// целое число, поэтому на время вызова память буфера закреплена.
	buf := new([unix.PathMax]byte)
	var pin runtime.Pinner
	pin.Pin(buf)
	defer pin.Unpin()
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETPATH, int(uintptr(unsafe.Pointer(buf)))); err != nil {
		return "", fmt.Errorf("F_GETPATH: %w", err)
	}
	return unix.ByteSliceToString(buf[:]), nil
}

func networkVolume(p string) bool {
	var st unix.Statfs_t
	return unix.Statfs(p, &st) == nil && st.Flags&unix.MNT_LOCAL == 0
}
