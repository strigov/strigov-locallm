package testutil

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// HostOptions — каталог хоста для тестов (NewHostDir). Все файлы — во временном каталоге теста.
type HostOptions struct {
	DefaultModel string   // swap.default_model; "" — нет
	Models       string   // строки моделей YAML с отступом 2; {models} заменяется каталогом моделей
	Stubs        []string // файлы в <Dir>\models: заголовок GGUF (llama, context_length 131072; имя с "mmproj" — проектор clip)
	Legacy       bool     // модели в locallm.yaml (режим legacy); иначе — в <Dir>\models.yaml (если Models не пуст)
	ServerExe    string   // llama.server_exe; "" — исполняемый файл теста
	NoServerExe  bool     // без ключа llama.server_exe (и default_args): хост без неявного рантайма (v3 §5.4)
	// ModelsText — models.yaml целым текстом (документы версии 2); {models} — каталог моделей, {dir} — Dir. Не пусто —
	// Models и Legacy не используются.
	ModelsText string
	LlamaPort  int    // llama.port; 0 — 18081
	StateFile  string // server.state_file; "" — <Dir>\state.json
}

// HostDir — пути тестового каталога хоста.
type HostDir struct {
	Dir        string // временный каталог теста; LOCALAPPDATA указывает на него
	Config     string // <Dir>\locallm.yaml
	ModelsFile string // <Dir>\models.yaml
	ModelsDir  string // <Dir>\models — единственный корень models_dirs
	Keys       string // <Dir>\keys.txt
	AdminKey   string // <Dir>\admin-key.txt
	State      string // server.state_file
}

// NewHostDir пишет locallm.yaml (и models.yaml в режиме file) во временный каталог и задаёт LOCALAPPDATA на него:
// тест не может задеть конфиг, ключи и состояние владельца. server.listen — 127.0.0.1:18080 (Load порт не занимает),
// vram.source — none, swap_cooldown — 0s, wait_timeout — 30s, stop_timeout — 5s, default_args — [].
func NewHostDir(t testing.TB, o HostOptions) HostDir {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	h := HostDir{Dir: dir, Config: filepath.Join(dir, "locallm.yaml"), ModelsFile: filepath.Join(dir, "models.yaml"),
		ModelsDir: filepath.Join(dir, "models"), Keys: filepath.Join(dir, "keys.txt"),
		AdminKey: filepath.Join(dir, "admin-key.txt"), State: o.StateFile}
	if h.State == "" {
		h.State = filepath.Join(dir, "state.json")
	}
	if err := os.MkdirAll(h.ModelsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range o.Stubs {
		if strings.Contains(strings.ToLower(s), "mmproj") {
			GGUF(t, filepath.Join(h.ModelsDir, s), "clip", "", 0)
		} else {
			GGUF(t, filepath.Join(h.ModelsDir, s), "llama", "", 131072)
		}
	}
	exe := o.ServerExe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			t.Fatal(err)
		}
	}
	port := o.LlamaPort
	if port == 0 {
		port = 18081
	}
	var b strings.Builder
	fmt.Fprintf(&b, "server:\n  listen: 127.0.0.1:18080\n  api_keys_file: '%s'\n  admin_key_file: '%s'\n  state_file: '%s'\n",
		h.Keys, h.AdminKey, h.State)
	if o.NoServerExe {
		fmt.Fprintf(&b, "llama:\n  port: %d\n  stop_timeout: 5s\n", port)
	} else {
		fmt.Fprintf(&b, "llama:\n  server_exe: '%s'\n  port: %d\n  default_args: []\n  stop_timeout: 5s\n", exe, port)
	}
	b.WriteString("swap:\n  swap_cooldown: 0s\n  wait_timeout: 30s\n")
	if o.DefaultModel != "" {
		fmt.Fprintf(&b, "  default_model: %s\n", o.DefaultModel)
	}
	fmt.Fprintf(&b, "vram:\n  source: none\nlogging:\n  dir: '%s'\nmodels_dirs: ['%s']\n", filepath.Join(dir, "logs"), h.ModelsDir)
	models := strings.ReplaceAll(o.Models, "{models}", h.ModelsDir)
	if o.ModelsText != "" {
		h.WriteModelsText(t, o.ModelsText)
	} else if o.Legacy {
		b.WriteString("models:\n" + models)
	} else if o.Models != "" {
		writeText(t, h.ModelsFile, "version: 1\nmodels:\n"+models)
	}
	writeText(t, h.Config, b.String())
	return h
}

// WriteModels перезаписывает models.yaml: version: 1 и строки моделей (отступ 2, {models} — каталог моделей);
// models "" — пустой каталог.
func (h HostDir) WriteModels(t testing.TB, models string) {
	t.Helper()
	if models == "" {
		writeText(t, h.ModelsFile, "version: 1\n")
		return
	}
	writeText(t, h.ModelsFile, "version: 1\nmodels:\n"+strings.ReplaceAll(models, "{models}", h.ModelsDir))
}

// WriteModelsText перезаписывает models.yaml целым текстом: {models} — каталог моделей, {dir} — Dir.
func (h HostDir) WriteModelsText(t testing.TB, text string) {
	t.Helper()
	writeText(t, h.ModelsFile, strings.NewReplacer("{models}", h.ModelsDir, "{dir}", h.Dir).Replace(text))
}

// StrataOption настраивает раскладку FakeStrata.
type StrataOption func(*strataCfg)

type strataCfg struct {
	exeCopy    bool
	runConfigs map[string]map[string]any
	preset     []string
}

// WithFakeStrataExe копирует собранный fakeupstream.exe в terminal\0.1.75.2\python\python.exe и создаёт components\.
func WithFakeStrataExe() StrataOption {
	return func(c *strataCfg) { c.exeCopy = true }
}

// WithFakeStrataRunConfig добавляет run-конфиг install\<name>.
func WithFakeStrataRunConfig(name string, cfg map[string]any) StrataOption {
	return func(c *strataCfg) {
		if c.runConfigs == nil {
			c.runConfigs = map[string]map[string]any{}
		}
		c.runConfigs[name] = cfg
	}
}

// WithFakeStrataPreset записывает preset.json в корень раскладки Strata (J8).
func WithFakeStrataPreset(args []string) StrataOption {
	return func(c *strataCfg) { c.preset = append([]string(nil), args...) }
}

// FakeStrata — раскладка установки Strata в root (как у kinds.Check): terminal\0.1.75.2\{python\python.exe,
// serve\server.py, VERSION}, components\ и junction terminal\current на папку версии. Возвращает root.
func FakeStrata(t testing.TB, root string, opts ...StrataOption) string {
	t.Helper()
	var sc strataCfg
	for _, opt := range opts {
		opt(&sc)
	}
	ver := filepath.Join(root, "terminal", "0.1.75.2")
	for _, f := range []string{filepath.Join("python", "python.exe"), filepath.Join("serve", "server.py")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ver, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeText(t, filepath.Join(ver, f), "")
	}
	if sc.exeCopy {
		exeBytes, err := os.ReadFile(BuildFakeUpstream(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ver, "python", "python.exe"), exeBytes, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeText(t, filepath.Join(ver, "VERSION"), "0.1.75.2\n")
	if err := os.MkdirAll(filepath.Join(root, "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "terminal", "current"), ver).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v\n%s", err, out)
	}
	if len(sc.runConfigs) > 0 {
		installDir := filepath.Join(root, "install")
		if err := os.MkdirAll(installDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, cfg := range sc.runConfigs {
			data, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(installDir, name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(sc.preset) > 0 {
		data, err := json.Marshal(sc.preset)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "preset.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// RunConfig пишет run-конфиг Strata (§5.5 п. 19) с args и, если vision, объектом vision. Возвращает path.
func RunConfig(t testing.TB, path string, args []string, vision bool) string {
	t.Helper()
	cfg := map[string]any{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "m", "args": args}
	if vision {
		cfg["vision"] = map[string]any{}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// GGUF пишет синтетический заголовок GGUF v3 без тензоров: general.architecture = arch, general.type = kind
// (если не пусто) и <arch>.context_length = ctx (если не 0).
func GGUF(t testing.TB, path, arch, kind string, ctx uint32) {
	t.Helper()
	writeGGUF(t, path, arch, kind, ctx, 0)
}

// GGUFEmbd — заголовок модели как у GGUF без general.type, с <arch>.context_length = ctx (если не 0) и
// <arch>.embedding_length = embd (если не 0).
func GGUFEmbd(t testing.TB, path, arch string, ctx, embd uint32) {
	t.Helper()
	writeGGUF(t, path, arch, "", ctx, embd)
}

// writeGGUF — общий писатель заголовка GGUF v3: пары general.architecture, general.type, <arch>.context_length и
// <arch>.embedding_length (последние три — если заданы; числа — uint32).
func writeGGUF(t testing.TB, path, arch, kind string, ctx, embd uint32) {
	t.Helper()
	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	str := func(s string) {
		le(uint64(len(s)))
		b.WriteString(s)
	}
	n := uint64(1)
	for _, set := range []bool{kind != "", ctx != 0, embd != 0} {
		if set {
			n++
		}
	}
	b.WriteString("GGUF")
	le(uint32(3)) // версия
	le(uint64(0)) // tensor_count
	le(n)         // kv_count
	str("general.architecture")
	le(uint32(8)) // строка
	str(arch)
	if kind != "" {
		str("general.type")
		le(uint32(8))
		str(kind)
	}
	if ctx != 0 {
		str(arch + ".context_length")
		le(uint32(4)) // uint32
		le(ctx)
	}
	if embd != 0 {
		str(arch + ".embedding_length")
		le(uint32(4)) // uint32
		le(embd)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeText(t testing.TB, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
