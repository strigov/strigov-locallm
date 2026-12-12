package hostfile

import "golang.org/x/sys/unix"

func moveFileNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}
