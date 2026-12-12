// Package hwtest — общий разбор переменных окружения hw-тестов (§14.1).
package hwtest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
)

type Model struct {
	Path string
	Args []string
}

// DefaultArgs — llama.default_args из §5.2.
var DefaultArgs = []string{"-ngl", "99", "-np", "1", "-fa", "on", "--cache-reuse", "256", "--no-webui"}

func need(t testing.TB, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set", name)
	}
	return v
}

func LlamaExe(t testing.TB) string   { return need(t, "LOCALLM_LLAMA_EXE") }
func SmallModel(t testing.TB) string { return need(t, "LOCALLM_SMALL_MODEL") }

// BigModels разбирает LOCALLM_BIG_MODELS: записи через ';', поля через '|': путь, затем аргументы.
func BigModels(t testing.TB) []Model {
	v := need(t, "LOCALLM_BIG_MODELS")
	var out []Model
	for _, rec := range strings.Split(v, ";") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		f := strings.Split(rec, "|")
		out = append(out, Model{Path: f[0], Args: f[1:]})
	}
	if len(out) == 0 {
		t.Skip("LOCALLM_BIG_MODELS has no entries")
	}
	return out
}

func splitSemicolon(t testing.TB, name string) []string {
	t.Helper()
	v := need(t, name)
	var out []string
	for _, rec := range strings.Split(v, ";") {
		rec = strings.TrimSpace(rec)
		if rec != "" {
			out = append(out, rec)
		}
	}
	if len(out) == 0 {
		t.Skipf("%s has no entries", name)
	}
	return out
}

// StrataRuntimes разбирает LOCALLM_STRATA_RUNTIMES: папки установок Strata через ';'.
func StrataRuntimes(t testing.TB) []string {
	t.Helper()
	return splitSemicolon(t, "LOCALLM_STRATA_RUNTIMES")
}

// StrataModels разбирает LOCALLM_STRATA_MODELS: пути run-конфигов Strata через ';'.
func StrataModels(t testing.TB) []string {
	t.Helper()
	return splitSemicolon(t, "LOCALLM_STRATA_MODELS")
}

// NoOrphans останавливает тест, если llama-server.exe, strata.exe, strata-vision.exe или сервер Strata
// (python.exe из terminal\current) уже запущен (чужой процесс исказит замеры).
func NoOrphans(t testing.TB) {
	t.Helper()
	for _, img := range []string{"llama-server.exe", "strata.exe", "strata-vision.exe"} {
		out, _ := exec.Command("tasklist", "/fi", "imagename eq "+img, "/fo", "csv", "/nh").Output()
		if strings.Contains(strings.ToLower(string(out)), img) {
			t.Fatalf("%s is already running; stop it before hw tests:\n%s", img, out)
		}
	}
	pyOut, _ := exec.Command("tasklist", "/fi", "imagename eq python.exe", "/fo", "csv", "/nh").Output()
	if strings.Contains(strings.ToLower(string(pyOut)), "python.exe") {
		psOut, _ := exec.Command("powershell", "-NoProfile", "-Command",
			`Get-CimInstance Win32_Process -Filter "Name='python.exe'" | ForEach-Object { "$($_.ProcessId)|$($_.ExecutablePath)|$($_.CommandLine)" }`).Output()
		if msg, found := findStrataPythonOrphan(string(psOut)); found {
			t.Fatalf("Strata server is already running; stop it before hw tests: %s", msg)
		}
	}
}

// findStrataPythonOrphan классифицирует вывод Win32_Process для python.exe по пути и командной строке,
// возвращая только PID и имя процесса (без аргументов командной строки, чтобы не раскрыть ключ API).
func findStrataPythonOrphan(psOut string) (string, bool) {
	for _, line := range strings.Split(psOut, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, `\terminal\current\`) || (strings.Contains(lower, `\terminal\`) && strings.Contains(lower, "serve.server")) {
			parts := strings.SplitN(trimmed, "|", 3)
			pid := strings.TrimSpace(parts[0])
			name := "python.exe"
			if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
				name = filepath.Base(strings.TrimSpace(parts[1]))
			}
			return fmt.Sprintf("PID=%s name=%s", pid, name), true
		}
	}
	return "", false
}

// Config — конфиг для hw-тестов с значениями §5.2. Моделям без RT ставится RT от config.LlamaRuntimeSpec(exe,
// DefaultArgs): супервизор берёт программу и default_args только из m.RT (§4.4 v3), командная строка прежняя.
func Config(t testing.TB, exe string, port int, models ...config.Model) *config.Config {
	t.Helper()
	for i := range models {
		if models[i].RT.Kind == "" {
			models[i].RT = config.LlamaRuntimeSpec(exe, DefaultArgs)
		}
	}
	return &config.Config{
		Server: config.Server{Listen: "127.0.0.1:8080"},
		Llama: config.Llama{ServerExe: exe, Port: port, DefaultArgs: append([]string{}, DefaultArgs...),
			LoadTimeout: 300 * time.Second, StopTimeout: 10 * time.Second, LogLines: 1000},
		Swap: config.Swap{SwapCooldown: 30 * time.Second, WaitTimeout: 210 * time.Second, VRAMFreeTimeout: 10 * time.Second,
			VRAMMarginMiB: 512, MaxQueue: 8, FailedTTL: 120 * time.Second},
		Vram:   config.Vram{Source: "auto"},
		Models: models,
	}
}
