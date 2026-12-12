//go:build windows || darwin || linux

package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

// FilterLlamaEnv исключает настройки llama-server, которыми управляет хост (LLAMA_API_KEY, LLAMA_ARG_*).
func FilterLlamaEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(name)
		if upper != "LLAMA_API_KEY" && !strings.HasPrefix(upper, "LLAMA_ARG_") {
			out = append(out, entry)
		}
	}
	return out
}

// StrataEnv строит окружение процесса сервера Strata (§6.5): удаляет STRATA_*, PYTHONHOME, PYTHONPATH, PYTHONSTARTUP,
// LLAMA_API_KEY и LLAMA_ARG_* (плюс PYTHONUTF8/PYTHONNOUSERSITE во избежание дублей), затем задаёт переменные хоста.
// STRATA_HOME задаётся только если <dir>\home существует и является каталогом.
func StrataEnv(env []string, dir string) []string {
	out := make([]string, 0, len(env)+7)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(name)
		switch {
		case strings.HasPrefix(upper, "STRATA_"),
			upper == "PYTHONHOME",
			upper == "PYTHONPATH",
			upper == "PYTHONSTARTUP",
			upper == "PYTHONUTF8",
			upper == "PYTHONNOUSERSITE",
			upper == "LLAMA_API_KEY",
			strings.HasPrefix(upper, "LLAMA_ARG_"):
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		"STRATA_DATA_DIR="+dir,
		"STRATA_COMPONENTS_DIR="+filepath.Join(dir, "components"),
		"STRATA_INSTALL_DIR="+filepath.Join(dir, "install"),
	)
	if st, err := os.Stat(filepath.Join(dir, "home")); err == nil && st.IsDir() {
		out = append(out, "STRATA_HOME="+filepath.Join(dir, "home"))
	}
	out = append(out,
		"PYTHONUTF8=1",
		"PYTHONNOUSERSITE=1",
		"STRATA_NO_PRESET=1",
	)
	return out
}
