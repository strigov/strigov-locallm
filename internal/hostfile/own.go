//go:build windows || darwin || linux

package hostfile

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// Own — правило П1 перед открытием path на запись, дозапись, ротацию, замену или удаление: файла нет или у него одно
// имя — ничего не делает (""); иначе переименовывает path в <path>.user-<UTC>.bak и возвращает это имя. Вызывающий
// пишет предупреждение в журнал (если это сам журнал — в stderr). Ошибка — файл не проверен или не переименован:
// писать в path нельзя.
func Own(path string) (string, error) {
	return OwnAs(path, path)
}

// OwnAs — Own для файла path, который сохраняется под именем base (<base>.user-<UTC>.bak): например, поколение
// журнала, уже перенесённое во временный каталог ротации. Ошибка — файл не проверен или не переименован: удалять,
// сдвигать и писать в него нельзя.
func OwnAs(path, base string) (string, error) {
	links, reparse, err := Info(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if links <= 1 && !reparse {
		return "", nil
	}
	return PreserveAs(path, base)
}

// Preserve переименовывает p в <p>.user-<UTC>.bak (при совпадении — .user-<UTC>-<n>.bak), не заменяя существующие
// файлы.
func Preserve(p string) (string, error) {
	return PreserveAs(p, p)
}

// PreserveAs переименовывает from в <base>.user-<UTC>.bak (при совпадении — .user-<UTC>-<n>.bak), не заменяя
// существующие файлы.
func PreserveAs(from, base string) (string, error) {
	base += ".user-" + time.Now().UTC().Format("20060102T150405Z")
	for i := 0; i < 1000; i++ {
		dst := base + ".bak"
		if i > 0 {
			dst = fmt.Sprintf("%s-%d.bak", base, i)
		}
		err := moveFileNoReplace(from, dst)
		if err == nil {
			return dst, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free backup name for %q", from)
}
