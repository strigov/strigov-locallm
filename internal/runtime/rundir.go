//go:build windows

package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/hostfile"
)

const (
	maxSharedSettingsPath = 260
	hostFilesName         = "locallm-host.json" // сведения о файлах, записанных хостом в run\<ключ>\
	maxHostFilesSize      = 64 << 10            // предел размера locallm-host.json: больше — чужой файл (Q11)
)

// sourceFileInfos — исходные файлы самой модели m (run-конфиг и файлы её списков смещений BiasFiles) и всех моделей
// действующего каталога (h.Sources) для отказа, если файл назначения в run, журнал движка или его архив — тот же
// файл под другим именем (SMB, жёсткая ссылка). Недоступный исходник другой модели пропускается.
// Сохранность чужих файлов в run от этой проверки не зависит: её обеспечивает правило владения (writeRunFiles).
func sourceFileInfos(m config.Model, h Host) ([]os.FileInfo, error) {
	fi, err := os.Stat(m.Path)
	if err != nil {
		return nil, prepareErr("model run config cannot be read", err)
	}
	sources := []os.FileInfo{fi}
	for _, p := range append(m.SourcePaths(), h.Sources...) {
		if p == m.Path {
			continue
		}
		if sfi, err := os.Stat(p); err == nil {
			sources = append(sources, sfi)
		}
	}
	return sources, nil
}

// prepareErr — отказ подготовки: msg уходит клиенту (GET /api/status failed[].message) и не содержит путей и
// текста системной ошибки; detail с подробностями — для журнала хоста (Q16).
func prepareErr(msg string, detail error) *Error {
	return &Error{Reason: "prepare", Message: msg, Err: detail}
}

func checkNotSameSource(dst string, sources []os.FileInfo) error {
	fi, err := os.Stat(dst)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return prepareErr("run file cannot be checked", fmt.Errorf("run file %q: %w", dst, err))
	}
	for _, src := range sources {
		if os.SameFile(src, fi) {
			return &Error{Reason: "prepare", Message: config.MsgHostDirFile}
		}
	}
	return nil
}

// runSubDir — проверка путей и границ подкаталога имени запуска (§6.2) без записи на диск.
func runSubDir(h Host, name string) (subDir, configPath, sharedPath, namePath string, err error) {
	if h.RunDir == "" {
		return "", "", "", "", &Error{Reason: "prepare", Message: "run directory is not configured"}
	}
	runDir := h.RunDir
	if abs, err := filepath.Abs(runDir); err == nil {
		runDir = abs
	}
	subDir = filepath.Join(runDir, RunKey(name))
	configPath = filepath.Join(subDir, "config.json")
	sharedPath = filepath.Join(subDir, "config.shared-settings.json")
	namePath = filepath.Join(subDir, "name.txt")
	if n := len(utf16.Encode([]rune(sharedPath))); n >= maxSharedSettingsPath {
		return "", "", "", "", &Error{
			Reason:  "prepare",
			Message: fmt.Sprintf("run directory path for %q is too long (%d UTF-16 code units; must be under %d)", name, n, maxSharedSettingsPath),
		}
	}
	if err := checkRunBoundary(runDir, subDir); err != nil {
		return "", "", "", "", err
	}
	return subDir, configPath, sharedPath, namePath, nil
}

// checkRunBoundary проверяет, что существующий каталог run и подкаталог имени не являются точкой повторной обработки
// (junction/symlink) (Q3, Q10, R11). Файлы подкаталога здесь не проверяются: точка повторной обработки под именем
// файла уходит в .bak по правилу П1 (hostfile.Own в writeRunFiles, §6.2).
func checkRunBoundary(runDir, subDir string) error {
	if fi, err := os.Lstat(runDir); err == nil {
		if gguf.IsReparse(fi) || !fi.IsDir() {
			return prepareErr("run directory is not a regular directory", fmt.Errorf("run directory %q is not a regular directory", runDir))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return prepareErr("run directory cannot be checked", fmt.Errorf("run directory %q: %w", runDir, err))
	}
	if fi, err := os.Lstat(subDir); err == nil {
		if gguf.IsReparse(fi) || !fi.IsDir() {
			return prepareErr("run subdirectory is not a regular directory", fmt.Errorf("run subdirectory %q is not a regular directory", subDir))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return prepareErr("run subdirectory cannot be checked", fmt.Errorf("run subdirectory %q: %w", subDir, err))
	}
	return nil
}

// writeRunFiles готовит подкаталог run\<ключ>\ и журнал движка (§6.2): убирает config.shared-settings.json,
// атомарно пишет config.json и name.txt, записывает сведения о своих файлах (locallm-host.json) и переносит журнал
// движка в .1 при превышении размера. Возвращает пути .bak, в которые сохранены чужие файлы (даже при ошибке).
//
// Правило владения: хост не уничтожает в run файл, который он сам не записал. config.json и name.txt
// перезаписываются, только если их SHA-256 совпадает с записанным хостом в прошлый раз (или содержимое не меняется);
// config.shared-settings.json удаляется, только если он изменён после прошлого запуска хоста (время изменения не
// раньше времени записи config.json хостом). Иначе файл переименовывается в <имя>.user-<UTC>.bak.
// Перед любым изменением на диске проверяется, что файл назначения не совпадает по os.SameFile с исходниками модели
// и всех моделей действующего каталога (Host.Sources, Q17) — дополнительный слой. Корректность от него не зависит:
// общее правило П1 (hostfile.Own) — файл назначения, журнал движка или его архив с несколькими именами (жёсткая
// ссылка) или ссылка уходит в .user-<UTC>.bak до любой записи, замены, ротации или удаления.
func writeRunFiles(subDir, configPath, sharedPath, namePath, name string, derived []byte, logDir, engineLog string, logMaxMiB int, sources []os.FileInfo) ([]string, error) {
	markerPath := filepath.Join(subDir, hostFilesName)
	for _, dst := range []string{sharedPath, configPath, namePath, markerPath, engineLog} {
		if err := checkNotSameSource(dst, sources); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		return nil, prepareErr("run subdirectory cannot be created", fmt.Errorf("run subdirectory %q: %w", subDir, err))
	}
	var preserved []string
	keep := func(p string) error {
		bak, err := hostfile.Preserve(p)
		if err != nil {
			return prepareErr("run file cannot be preserved as backup", fmt.Errorf("preserve %q: %w", p, err))
		}
		preserved = append(preserved, bak)
		return nil
	}
	own := func(p string) error { // П1
		bak, err := hostfile.Own(p)
		if err != nil {
			return prepareErr("run file cannot be preserved as backup", fmt.Errorf("own %q: %w", p, err))
		}
		if bak != "" {
			preserved = append(preserved, bak)
		}
		return nil
	}
	for _, p := range []string{markerPath, sharedPath, configPath, namePath} {
		if err := own(p); err != nil {
			return preserved, err
		}
	}

	hf, ok := readHostFiles(markerPath)
	if !ok {
		if err := keep(markerPath); err != nil {
			return preserved, err
		}
	}
	if fi, err := os.Stat(sharedPath); err == nil {
		if hf != nil && appearedSince(fi, hf.Written) {
			if err := os.Remove(sharedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return preserved, prepareErr("run file cannot be removed", fmt.Errorf("remove %q: %w", sharedPath, err))
			}
		} else if err := keep(sharedPath); err != nil {
			return preserved, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return preserved, prepareErr("run file cannot be checked", fmt.Errorf("run file %q: %w", sharedPath, err))
	}
	next := hostFiles{Config: sha256Hex(derived), Name: sha256Hex([]byte(name))}
	for _, f := range []struct{ path, recorded, next string }{
		{configPath, hf.config(), next.Config},
		{namePath, hf.name(), next.Name},
	} {
		sum, err := fileSHA256(f.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return preserved, prepareErr("run file cannot be read", fmt.Errorf("run file %q: %w", f.path, err))
		}
		if sum == f.next || (f.recorded != "" && sum == f.recorded) {
			continue
		}
		if err := keep(f.path); err != nil {
			return preserved, err
		}
	}

	if err := writeFileAtomic(configPath, derived); err != nil {
		return preserved, prepareErr("derived config cannot be written", fmt.Errorf("write derived config %q: %w", configPath, err))
	}
	if err := writeFileAtomic(namePath, []byte(name)); err != nil {
		return preserved, prepareErr("run file cannot be written", fmt.Errorf("write %q: %w", namePath, err))
	}
	if fi, err := os.Stat(configPath); err == nil {
		next.Written = fi.ModTime().UTC()
	}
	mb, err := json.Marshal(next)
	if err == nil {
		err = writeFileAtomic(markerPath, mb)
	}
	if err != nil {
		return preserved, prepareErr("run file cannot be written", fmt.Errorf("write %q: %w", markerPath, err))
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return preserved, prepareErr("log directory cannot be created", fmt.Errorf("log directory %q: %w", logDir, err))
	}
	// П1: журнал движка (его откроет на дозапись сервер Strata) — до запуска движка; архив .1 — в rotateEngineLog.
	if err := own(engineLog); err != nil {
		return preserved, err
	}
	if err := rotateEngineLog(engineLog, logMaxMiB, sources, own); err != nil {
		var re *Error
		if errors.As(err, &re) {
			return preserved, err
		}
		return preserved, prepareErr("engine log cannot be rotated", fmt.Errorf("rotate engine log %q: %w", engineLog, err))
	}
	return preserved, nil
}

// hostFiles — содержимое locallm-host.json: SHA-256 последних config.json и name.txt, записанных хостом, и время
// изменения config.json после записи (начало прошлого запуска).
type hostFiles struct {
	Config  string    `json:"config.json"`
	Name    string    `json:"name.txt"`
	Written time.Time `json:"written"`
}

func (h *hostFiles) config() string {
	if h == nil {
		return ""
	}
	return h.Config
}

func (h *hostFiles) name() string {
	if h == nil {
		return ""
	}
	return h.Name
}

// readHostFiles читает locallm-host.json: (nil, true) — файла нет; (nil, false) — файл есть, но это не сведения
// хоста (его надо сохранить, а не перезаписать).
func readHostFiles(p string) (*hostFiles, bool) {
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	defer f.Close()
	// Не больше предела маркера: больший файл — не сведения хоста и целиком в память не читается (Q11).
	b, err := io.ReadAll(io.LimitReader(f, maxHostFilesSize+1))
	if err == nil && len(b) > maxHostFilesSize {
		return nil, false
	}
	var hf hostFiles
	if err != nil || json.Unmarshal(b, &hf) != nil || hf.Config == "" || hf.Name == "" || hf.Written.IsZero() {
		return nil, false
	}
	return &hf, true
}

// appearedSince — файл изменён не раньше since (его записал сервер Strata после прошлого запуска хоста).
// Скопированный или перенесённый в run файл сохраняет прежнее время изменения и сюда не подходит. Время создания
// не используется: NTFS переносит его на файл, пересозданный с тем же именем (туннелирование).
func appearedSince(fi os.FileInfo, since time.Time) bool {
	return !fi.ModTime().Before(since)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// rotateEngineLog переносит журнал движка в .1 при превышении размера; перед переносом .1 проверяется на совпадение
// с исходниками модели (только при фактической ротации), затем по правилу П1 (own) уводится в .bak, если у него
// несколько имён.
func rotateEngineLog(path string, maxMiB int, sources []os.FileInfo, own func(string) error) error {
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Size() <= int64(maxMiB)<<20 {
		return nil
	}
	if err := checkNotSameSource(path+".1", sources); err != nil {
		return err
	}
	if err := own(path + ".1"); err != nil {
		return err
	}
	return moveFileEx(path, path+".1")
}

// writeFileAtomic пишет data во временный файл в том же каталоге и заменяет path через MoveFileEx без .bak (§6.2).
// Временный файл создаётся и удаляется по расширенному пути: его имя длиннее проверенного порога 260 символов (Q11).
func writeFileAtomic(path string, data []byte) error {
	dir := hostfile.ExtendedPath(filepath.Dir(path))
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	moved := false
	defer func() {
		if !moved {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := moveFileEx(tmpName, path); err != nil {
		return err
	}
	moved = true
	return nil
}

// moveFileEx — MoveFileEx с заменой; пути передаются расширенными (\\?\), как в moveFileNoReplace (Q11).
func moveFileEx(from, to string) error {
	f, err := windows.UTF16PtrFromString(hostfile.ExtendedPath(from))
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(hostfile.ExtendedPath(to))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(f, t, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
