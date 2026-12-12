//go:build windows

// Package hostfile — общее правило записи хоста в его служебные папки (§6.2, П1): каталог run со всеми
// подкаталогами и папка журналов logging.dir. Хост не пишет, не дописывает, не ротирует, не перезаписывает и не
// удаляет файл, у которого больше одного имени (NTFS link count > 1) или который является точкой повторной обработки
// (ссылкой): такой файл переименовывается в <имя>.user-<UTC>.bak — переименование имени не меняет содержимое другого
// имени, — и работа продолжается со свежим файлом. Все места записи в служебные папки идут через Own.
package hostfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Info — число имён файла (GetFileInformationByHandle → NumberOfLinks) и признак точки повторной обработки; сам
// файл ссылки не раскрывается (FILE_FLAG_OPEN_REPARSE_POINT). Файла нет — ошибка os.ErrNotExist.
func Info(path string) (links uint32, reparse bool, err error) {
	p, err := windows.UTF16PtrFromString(ExtendedPath(path))
	if err != nil {
		return 0, false, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return 0, false, os.ErrNotExist
		}
		return 0, false, err
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, false, err
	}
	return fi.NumberOfLinks, fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

// moveFileNoReplace — MoveFileEx без MOVEFILE_REPLACE_EXISTING; пути — расширенные (имя .bak может быть длиннее
// MAX_PATH).
func moveFileNoReplace(from, to string) error {
	f, err := windows.UTF16PtrFromString(ExtendedPath(from))
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(ExtendedPath(to))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(f, t, windows.MOVEFILE_WRITE_THROUGH)
}

// ExtendedPath — абсолютный путь с префиксом \\?\ (UNC — \\?\UNC\): работает с путями длиннее MAX_PATH и без
// opt-in длинных путей у процесса.
func ExtendedPath(p string) string {
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return p // уже расширенный или DOS-device путь
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	switch {
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	default:
		return `\\?\` + p
	}
}
