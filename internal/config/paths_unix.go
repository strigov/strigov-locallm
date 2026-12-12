//go:build darwin || linux

package config

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"golang.org/x/sys/unix"
)

const (
	msgAbsPath         = "must be an absolute path"
	msgPanelPlain      = "must be an absolute path starting with /"
	msgRuntimeDir      = "must be an absolute path to a folder on a local disk"
	pathSeparators     = "/"
	backupPatternFlags = ""
)

// DefaultConfigPath — ~/Library/Application Support/locallm/locallm.yaml на macOS,
// $XDG_CONFIG_HOME/locallm/locallm.yaml (обычно ~/.config) на Linux.
func DefaultConfigPath() string {
	return appPath("locallm.yaml")
}

func appPath(name string) string {
	dir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(dir) {
		return "" // не создавать ключи в рабочем каталоге без HOME
	}
	return filepath.Join(dir, "locallm", name)
}

func defaultFile(name string) string {
	// Путь уже раскрыт системой. Не интерпретировать % в имени домашней папки как %VAR%.
	return strings.ReplaceAll(appPath(name), "%", "%%")
}

func pathEqual(a, b string) bool { return a == b }
func pathKey(s string) string    { return s }
func folderKey(s string) string  { return s }

// В POSIX link/.. относится к родителю цели ссылки. Не сворачиваем путь до раскрытия ссылок.
func absolutePath(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	base, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return base + "/" + p, nil
}

// filepath.Dir вызвал бы Clean и потерял цель link/.. при поиске существующего предка.
func parentPath(p string) string {
	dir, _ := filepath.Split(strings.TrimRight(p, "/"))
	if dir = strings.TrimRight(dir, "/"); dir != "" {
		return dir
	}
	if filepath.IsAbs(p) {
		return "/"
	}
	return "."
}

func runtimeProgram(dir, exe string) string {
	return strings.TrimRight(dir, "/") + "/" + exe
}

func checkRegular(errs *[]error, field, p string, st os.FileInfo) bool {
	if !st.Mode().IsRegular() {
		*errs = append(*errs, FieldError{field, "must be a regular file"})
		return false
	}
	if field == "llama.server_exe" && !kinds.IsExecutable(p) {
		*errs = append(*errs, FieldError{field, "must be executable"})
		return false
	}
	return true
}

// На POSIX том не определяется по префиксу строки. Проверка по корням выполняется
// только по окончательному каноническому пути, в том числе для ссылок /var → /private/var.
func onRootVolume(roots []string, p string) bool {
	return len(roots) != 0 && plainAbsPath(p)
}

func localVolume(p string) bool { return !isUNC(p) && !networkVolume(p) }

func plainAbsPath(p string) bool {
	return filepath.IsAbs(p) && !isUNC(p)
}

func within(root, p string) bool {
	return root != "" && p != root && strings.HasPrefix(p, strings.TrimRight(root, "/")+"/")
}

func withinPath(p, dir string) bool { return p == dir || within(dir, p) }

// Файл уже синхронизирован и закрыт. Rename заменяет имя атомарно в том же каталоге.
// После успешной замены нельзя сообщать об откате, даже если том не поддерживает fsync каталога.
func replaceFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(to)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// Не блокировать сохранение каталога на FIFO, подставленном вместо списка смещений.
func openBiasFile(path string) (io.ReadCloser, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, os.ErrInvalid
	}
	return f, nil
}
