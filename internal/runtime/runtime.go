//go:build windows || darwin || linux

// Package runtime реализует распознавание папок рантаймов, подготовку запуска (Prepare), каталог run, окружение,
// журнал движка и поиск run-конфигов Strata (§4.3, §6, §9).
package runtime

import (
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// Probe — сведения о папке рантайма (§4.3).
type Probe = kinds.Probe

// Detect распознаёт папку рантайма (§5.2): llama или, в Windows, Strata.
func Detect(dir string) Probe {
	return kinds.Detect(dir, config.Canonical)
}

// Launch — готовый запуск процесса рантайма и сведения для строки журнала launch prepared (§4.3, §14).
type Launch struct {
	Exe         string
	Args        []string
	Dir         string
	Env         []string // итоговое окружение процесса
	ReadyLoaded bool     // готовность: /health 200 и "loaded": true

	// Сведения для строки launch prepared (§14); у llama пусты.
	Source     string
	Derived    string
	Overridden []string
	Dropped    []string

	// Фактические метаданные запущенной модели Strata из Prepare; передаются в снимок поколения.
	ContextLength int
	Vision        bool

	// Пути .bak, в которые Prepare сохранил чужие файлы подкаталога run (правило владения §6.2); заполняется и при
	// ошибке подготовки, если переименование уже произошло. Супервизор пишет о каждом предупреждение в журнал хоста.
	Preserved []string
}

// Host — значения хоста из locallm.yaml, которые меняются только перезапуском (§4.3).
type Host struct {
	Port      int      // llama.port
	RunDir    string   // <каталог locallm.yaml>\run
	LogDir    string   // logging.dir
	LogMaxMiB int      // logging.max_size_mib
	Environ   []string // окружение процесса хоста
	Sources   []string // исходные файлы всех моделей действующего каталога (CatalogSources): с ними сверяются записи Prepare
}

// HostFrom собирает Host из стартового конфига (§4.3, §6.2).
func HostFrom(cfg *config.Config) Host {
	if cfg == nil {
		return Host{Environ: os.Environ()}
	}
	return Host{
		Port:      cfg.Llama.Port,
		RunDir:    config.HostRunDir(cfg.Path),
		LogDir:    cfg.Logging.Dir,
		LogMaxMiB: cfg.Logging.MaxSizeMiB,
		Environ:   os.Environ(),
	}
}

// Error — отказ подготовки запуска (§4.3, §7.1): runtime_unavailable или prepare.
type Error struct {
	Reason  string // "runtime_unavailable" или "prepare"
	Key     string // ключ топологии или имя флага для launch refused (§14)
	Message string
	Err     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

// RunKey — имя подкаталога в каталоге run для имени запуска (§6.2): "m-" + hex UTF-8 в нижнем регистре.
func RunKey(name string) string {
	return "m-" + hex.EncodeToString([]byte(name))
}

// EngineLogPath — путь журнала движка Strata (§6.2, ПР10): <logging.dir>\strata-<ключ>.engine.log.
func EngineLogPath(h Host, name string) string {
	return filepath.Join(h.LogDir, "strata-"+RunKey(name)+".engine.log")
}
