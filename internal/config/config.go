// Package config читает и проверяет locallm.yaml (§5).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Path       string
	Version    string
	Server     Server
	Llama      Llama
	Swap       Swap
	Vram       Vram
	Logging    Logging
	ModelsMode string   // ModeFile или ModeLegacy (§5.1 спецификации v2)
	ModelsFile string   // абсолютный путь models.yaml (§5.2)
	ModelsDirs []string // канонические корни models_dirs (§5.2, PV1); недоступные пропущены
	// ModelsDirsSource — models_dirs как в locallm.yaml, без раскрытия %VAR% (переход на версию 2, §5.4 v3); ключа нет — nil.
	ModelsDirsSource []string
	ModelsDoc        *ModelsDoc // документ моделей: строки до раскрытия %VAR% (§4.4)
	ModelsETag       string     // режим file: ETag прочитанного models_file ("absent" — файла не было); legacy — "". WithModels копирует его, новый ставит вызывающий после записи
	Models           []Model    // развёрнутый каталог (§5.4) в порядке файла
	Warnings         []string   // предупреждения загрузки (§5.2 v2); main пишет их в журнал строкой "config warning"
	Runtimes         []Runtime  // рантаймы каталога в порядке документа (§4.3 v3); у версии 1 — неявный llama, если есть
	DocVersion       int        // версия документа моделей: 1 или 2 (legacy и отсутствующий файл — 1)
	// ModelWarnings — предупреждения имён запуска Strata (context_not_pinned, topology_unsupported,
	// override_not_applied; ПР8), вычисленные при сборке каталога; nil — предупреждений нет.
	ModelWarnings map[string][]string
	// BiasLists — файлы списков смещений, прочитанные при сборке каталога, в порядке первого упоминания (§14 v3:
	// строка журнала bias list loaded); содержимое файлов здесь не хранится.
	BiasLists []BiasList
}

type Server struct {
	Listen       string
	APIKeysFile  string
	AdminKeyFile string   // §5.2 спецификации v2
	AdminHosts   []string // нижний регистр, IPv6 без скобок (§5.2 v2)
	StateFile    string   // §5.2 v2
}

type Llama struct {
	ServerExe         string
	ServerExeSource   string // как в locallm.yaml, без раскрытия %VAR% — для перехода на версию 2 (§5.4 v3)
	Port              int
	DefaultArgs       []string
	DefaultArgsSource []string // как в locallm.yaml, без раскрытия %VAR% — для панели (PV4, §12.2 v2)
	LoadTimeout       time.Duration
	StopTimeout       time.Duration
	LogLines          int
	defaultArgsSet    bool // ключ default_args задан в locallm.yaml (предупреждение K4 у документа версии 2)
}

type Swap struct {
	DefaultModel    string
	SwapCooldown    time.Duration
	WaitTimeout     time.Duration
	VRAMFreeTimeout time.Duration
	VRAMMarginMiB   int64
	MaxQueue        int
	FailedTTL       time.Duration
}

type Vram struct {
	Source string
}

type Logging struct {
	Dir        string
	Level      string
	MaxSizeMiB int
	MaxFiles   int
}

type Model struct {
	ID            string      // имя для клиентов: "<base>" или "<base>-<profile>" (§5.4 спецификации v2)
	Base          string      // ключ модели в файле
	Profile       string      // "" — базовый вариант
	RT            RuntimeSpec // рантайм этого имени запуска (§4.4 v3); нулевой — литералы тестов: программа из Llama
	Path          string      // после раскрытия %VAR%; llama: .gguf, strata: run-конфиг .json
	Args          []string    // args модели, затем args профиля; после раскрытия %VAR%
	ContextLength int
	Vision        bool      // модель принимает картинки (§6.6 v3; только strata)
	Variants      []Variant // варианты запроса этого имени запуска (§8 v3); nil — вариантов нет
	// BiasFiles — пути файлов списков смещений вариантов (без содержимого): исходные файлы модели для проверки
	// источников в Prepare (§6.2). В отличие от Variants, сохраняются в каталоге планировщика.
	BiasFiles []string
}

// SourcePaths — пути исходных файлов модели (§6.2): run-конфиг Strata и файлы списков смещений (BiasFiles), без
// повторов. Пути .gguf сюда не входят: их хост не трогает (NAS). Общий список для config и runtime (R6).
func (m Model) SourcePaths() []string {
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if m.RT.Kind == KindStrata {
		add(m.Path)
	}
	for _, p := range m.BiasFiles {
		add(p)
	}
	return out
}

// SameLaunch — совпадают ли Path, Args и запускные поля RT: Kind, Dir, Exe, Argv0, DefaultArgs (§4.4 спецификации v2
// и v3); основа restart_required (§6.8). RT.Available, RT.Problem и RT.ID не учитываются.
func (m Model) SameLaunch(o Model) bool {
	return m.Path == o.Path && slices.Equal(m.Args, o.Args) && m.RT.Kind == o.RT.Kind && m.RT.Dir == o.RT.Dir &&
		m.RT.Exe == o.RT.Exe && m.RT.Argv0 == o.RT.Argv0 && slices.Equal(m.RT.DefaultArgs, o.RT.DefaultArgs)
}

// Значения по умолчанию — таблица §5.2. Меняются только вместе со спецификацией.
var defaultArgs = []string{"-ngl", "99", "-np", "1", "-fa", "on", "--cache-reuse", "256", "--no-webui"}

// BuiltinDefaultArgs — копия встроенных аргументов llama-server (§5.2), которые применяет buildRuntime при
// отсутствии default_args у рантайма llama в models.yaml версии 2.
func BuiltinDefaultArgs() []string { return slices.Clone(defaultArgs) }

const defaultListen = "127.0.0.1:8080"

// Load читает, раскрывает и проверяет конфиг и модели (§5.1 спецификации v2). Все нарушения возвращаются одной ошибкой.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return load(path, data, readModelsLimited) // models_file: не больше 1 МиБ + 1 байт в памяти (F3-D1)
}

// load — Load по уже прочитанным байтам locallm.yaml; readModels читает models_file (Migrate подставляет новый
// файл из памяти).
func load(path string, data []byte, readModels func(string) ([]byte, error)) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	c, models, errs := parse(abs, data)
	if c != nil {
		c.Path = path
		errs = append(errs, loadModels(c, models, readModels)...)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("config %s:\n%w", path, errors.Join(errs...))
	}
	return c, nil
}

// parse разбирает глобальные настройки locallm.yaml; abs — его абсолютный путь (от него считается models_file
// по умолчанию). Узел models возвращается как есть (Kind 0 — ключа нет): его разбирает loadModels.
func parse(abs string, data []byte) (*Config, *yaml.Node, []error) {
	var raw rawConfig
	var errs []error
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return nil, nil, []error{fmt.Errorf("yaml: %s", safeYAMLError(err.Error()))}
		}
		for _, m := range te.Errors {
			errs = append(errs, errors.New(safeYAMLError(m)))
		}
	}
	c := &Config{}
	c.Server.Listen = strOr(raw.Server.Listen, defaultListen)
	c.Server.APIKeysFile = expandField(&errs, "server.api_keys_file", strOr(raw.Server.APIKeysFile, defaultFile("keys.txt")))
	c.Server.AdminKeyFile = expandField(&errs, "server.admin_key_file", strOr(raw.Server.AdminKeyFile, defaultFile("admin-key.txt")))
	c.Server.AdminHosts = raw.Server.AdminHosts
	c.Server.StateFile = expandField(&errs, "server.state_file", strOr(raw.Server.StateFile, defaultFile("state.json")))
	c.Llama.ServerExeSource = strOr(raw.Llama.ServerExe, "")
	c.Llama.defaultArgsSet = raw.Llama.DefaultArgs != nil
	c.Llama.Port = intOr(raw.Llama.Port, 8081)
	if raw.Llama.DefaultArgs != nil {
		c.Llama.DefaultArgs = append([]string{}, defaultArgs...) // раскрытые значения ставит applyLegacy
		c.Llama.DefaultArgsSource = append([]string{}, *raw.Llama.DefaultArgs...)
	} else {
		c.Llama.DefaultArgs = append([]string{}, defaultArgs...)
		c.Llama.DefaultArgsSource = append([]string{}, defaultArgs...)
	}
	c.Llama.LoadTimeout = durOr(raw.Llama.LoadTimeout, 300*time.Second)
	c.Llama.StopTimeout = durOr(raw.Llama.StopTimeout, 10*time.Second)
	c.Llama.LogLines = intOr(raw.Llama.LogLines, 1000)
	c.Swap.DefaultModel = strOr(raw.Swap.DefaultModel, "")
	c.Swap.SwapCooldown = durOr(raw.Swap.SwapCooldown, 30*time.Second)
	c.Swap.WaitTimeout = durOr(raw.Swap.WaitTimeout, 210*time.Second)
	c.Swap.VRAMFreeTimeout = durOr(raw.Swap.VRAMFreeTimeout, 10*time.Second)
	c.Swap.VRAMMarginMiB = 512
	if raw.Swap.VRAMMarginMiB != nil {
		c.Swap.VRAMMarginMiB = *raw.Swap.VRAMMarginMiB
	}
	c.Swap.MaxQueue = intOr(raw.Swap.MaxQueue, 8)
	c.Swap.FailedTTL = durOr(raw.Swap.FailedTTL, 120*time.Second)
	c.Vram.Source = strOr(raw.Vram.Source, "auto")
	c.Logging.Dir = expandField(&errs, "logging.dir", strOr(raw.Logging.Dir, defaultFile("logs")))
	c.Logging.Level = strOr(raw.Logging.Level, "info")
	c.Logging.MaxSizeMiB = intOr(raw.Logging.MaxSizeMiB, 10)
	c.Logging.MaxFiles = intOr(raw.Logging.MaxFiles, 5)
	if raw.ModelsFile != nil {
		c.ModelsFile = expandField(&errs, "models_file", *raw.ModelsFile)
	} else {
		c.ModelsFile = filepath.Join(filepath.Dir(abs), "models.yaml") // уже абсолютный, %VAR% не раскрывается
	}
	if raw.ModelsDirs != nil {
		c.ModelsDirsSource = slices.Clone(raw.ModelsDirs)
	}

	errs = append(errs, validate(c)...)
	errs = append(errs, distinctFiles(abs, c)...)
	return c, &raw.Models, errs
}

// Model ищет модель по точному имени (с учётом регистра).
func (c *Config) Model(id string) (Model, bool) {
	for _, m := range c.Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// ModelIDs — имена моделей в порядке файла.
func (c *Config) ModelIDs() []string {
	ids := make([]string, len(c.Models))
	for i, m := range c.Models {
		ids[i] = m.ID
	}
	return ids
}

// Argv — итоговая командная строка llama-server (§7.2 п. 2): программа и default_args — из m.RT (§4.4 v3), у нулевого
// RT (литералы тестов) — из Llama, как в v2. Только для моделей вида llama: у модели Strata не вызывается (ПР8, ПР11).
func (c *Config) Argv(m Model) []string {
	exe, def := c.Llama.ServerExe, c.Llama.DefaultArgs
	if m.RT.Kind != "" {
		exe, def = m.RT.Argv0, m.RT.DefaultArgs
	}
	argv := make([]string, 0, 7+len(def)+len(m.Args))
	argv = append(argv, exe)
	argv = append(argv, def...)
	argv = append(argv, m.Args...)
	return append(argv, "-m", m.Path, "--host", "127.0.0.1", "--port", strconv.Itoa(c.Llama.Port))
}

func strOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func durOr(p *Duration, def time.Duration) time.Duration {
	if p == nil {
		return def
	}
	return time.Duration(*p)
}
