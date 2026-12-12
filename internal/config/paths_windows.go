package config

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const (
	msgPanelPlain      = `must be a plain absolute path (no \\?\ or \\.\ prefix, no ':' after the drive letter)`
	msgAbsPath         = `must be an absolute path (C:\... or \\server\share\...)`
	pathSeparators     = "\\/"
	backupPatternFlags = "(?i)"
)

// msgRuntimeDir — папка рантайма не годится (§5.2): текст без значения.
const msgRuntimeDir = `must be an absolute path to a folder on a local disk (no \\?\ or \\.\ prefix, no ':' after the drive letter)`

// DefaultConfigPath — %LOCALAPPDATA%\locallm\locallm.yaml (§4.7).
func DefaultConfigPath() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "locallm", "locallm.yaml")
}

func defaultFile(name string) string                           { return "%LOCALAPPDATA%\\locallm\\" + name }
func pathEqual(a, b string) bool                               { return strings.EqualFold(a, b) }
func absolutePath(p string) (string, error)                    { return filepath.Abs(p) }
func parentPath(s string) string                               { return filepath.Dir(s) }
func pathKey(s string) string                                  { return strings.ToLower(s) }
func folderKey(s string) string                                { return pathKey(strings.TrimRight(s, "\\")) }
func checkRegular(_ *[]error, _, _ string, _ os.FileInfo) bool { return true }
func openBiasFile(path string) (io.ReadCloser, error)          { return os.Open(path) }
func runtimeProgram(dir, exe string) string                    { return strings.TrimRight(dir, `\/`) + `\` + exe }

func replaceFile(from, to string) error {
	f, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(f, t, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// onRootVolume — том пути p (буква диска или \\сервер\ресурс) совпадает с томом одного из корней, без учёта регистра.
// Только текст: путь панели на чужом томе отвергается до Canonical, который открыл бы файл на чужом сервере
// (F4-D2 ledger первого плана). Пустой том (относительный путь) — false.
func onRootVolume(roots []string, p string) bool {
	v := filepath.VolumeName(strings.ReplaceAll(p, "/", `\`))
	if v == "" {
		return false
	}
	for _, r := range roots {
		if strings.EqualFold(filepath.VolumeName(r), v) {
			return true
		}
	}
	return false
}

// driveType — тип диска корня тома (windows.GetDriveType); тесты подменяют, чтобы изобразить сетевой диск.
var driveType = func(volume string) uint32 {
	root := volume + `\`
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return windows.DRIVE_UNKNOWN
	}
	return windows.GetDriveType(p)
}

// localVolume — путь на локальном несъёмном или съёмном диске: не UNC, тип тома по букве диска (без обращения к папке).
func localVolume(p string) bool {
	if isUNC(p) {
		return false
	}
	switch driveType(filepath.VolumeName(p)) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE:
		return true
	}
	return false
}

// networkVolume — сетевой путь: UNC или буква сетевого диска. Отсутствующий том сетевым не считается (папка
// рантайма на нём — недоступный рантайм, §5.2).
func networkVolume(p string) bool {
	return isUNC(p) || driveType(filepath.VolumeName(p)) == windows.DRIVE_REMOTE
}

// plainAbsPath — PV7: абсолютный путь без префиксов \\?\, \\.\ и \??\ (с любыми разделителями) и без ':' нигде,
// кроме буквы диска (альтернативные потоки NTFS).
func plainAbsPath(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	q := strings.ReplaceAll(p, "/", `\`)
	for _, prefix := range []string{`\\?\`, `\\.\`, `\??\`} {
		if strings.HasPrefix(q, prefix) {
			return false
		}
	}
	i := strings.LastIndexByte(p, ':')
	return i < 0 || i == 1
}

// within — лежит ли канонический путь p внутри канонического корня root: без учёта регистра и только по границе
// разделителя (C:\models2\x.gguf не внутри C:\models). Если свёртка регистра меняет длину в байтах, ответ «нет» —
// безопасная сторона.
func within(root, p string) bool {
	if len(p) <= len(root) || !strings.EqualFold(p[:len(root)], root) {
		return false
	}
	return strings.HasSuffix(root, `\`) || p[len(root)] == '\\'
}
