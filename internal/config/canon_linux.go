package config

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Canonical раскрывает ссылки и возвращает абсолютный путь без раскрытия значений в ошибках.
func Canonical(path string) (string, error) {
	if path == "" {
		return "", os.ErrInvalid
	}
	abs, err := absolutePath(path)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return "", pe.Err
	}
	return abs, err
}

func networkVolume(p string) bool {
	var st unix.Statfs_t
	if unix.Statfs(p, &st) != nil {
		return false
	}
	switch uint32(st.Type) {
	case unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC,
		unix.AFS_SUPER_MAGIC, unix.CODA_SUPER_MAGIC, unix.NCP_SUPER_MAGIC:
		return true
	}
	return false
}
