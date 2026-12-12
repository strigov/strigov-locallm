//go:build windows

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/testutil"
)

// testEnv создаёт заглушки файлов, на которые ссылаются testdata/config/*.yaml, и задаёт LOCALLM_TEST_DIR.
func testEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"llama-server.exe", "model.gguf", "MODEL2.GGUF", "mmproj.gguf", "template.jinja", "model.bin",
		filepath.Join("dir with space", "model.gguf"), "shard-00001-of-00002.gguf", "shard-00002-of-00002.gguf",
		"lonely-00001-of-00003.gguf", "lonely-00002-of-00003.gguf"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LOCALLM_TEST_DIR", dir)
	t.Setenv("LOCALAPPDATA", dir)
	return dir
}

func fixture(name string) string { return filepath.Join("..", "..", "testdata", "config", name) }

func TestLoadMinimalAppliesDefaults(t *testing.T) {
	dir := testEnv(t)
	c, err := Load(fixture("valid_minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(fixture("valid_minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	local := os.Getenv("LOCALAPPDATA")
	canonDir, err := Canonical(dir)
	if err != nil {
		t.Fatal(err)
	}
	defs := []string{"-ngl", "99", "-np", "1", "-fa", "on", "--cache-reuse", "256", "--no-webui"}
	rt := Runtime{ID: "llama", Kind: "llama", Dir: canonDir, Exe: "llama-server.exe", DefaultArgs: defs, Implicit: true,
		Argv0: dir + `\llama-server.exe`, Available: true}
	spec := RuntimeSpec{ID: "llama", Kind: "llama", Dir: canonDir, Exe: "llama-server.exe", Argv0: dir + `\llama-server.exe`,
		DefaultArgs: defs, Available: true}
	want := Config{
		Path: fixture("valid_minimal.yaml"),
		Server: Server{Listen: "127.0.0.1:8080", APIKeysFile: local + `\locallm\keys.txt`,
			AdminKeyFile: local + `\locallm\admin-key.txt`, StateFile: local + `\locallm\state.json`},
		Llama: Llama{ServerExe: dir + `\llama-server.exe`, ServerExeSource: `%LOCALLM_TEST_DIR%\llama-server.exe`, Port: 8081,
			DefaultArgs:       []string{"-ngl", "99", "-np", "1", "-fa", "on", "--cache-reuse", "256", "--no-webui"},
			DefaultArgsSource: []string{"-ngl", "99", "-np", "1", "-fa", "on", "--cache-reuse", "256", "--no-webui"},
			LoadTimeout:       300 * time.Second, StopTimeout: 10 * time.Second, LogLines: 1000},
		Swap: Swap{SwapCooldown: 30 * time.Second, WaitTimeout: 210 * time.Second, VRAMFreeTimeout: 10 * time.Second,
			VRAMMarginMiB: 512, MaxQueue: 8, FailedTTL: 120 * time.Second},
		Vram:       Vram{Source: "auto"},
		Logging:    Logging{Dir: local + `\locallm\logs`, Level: "info", MaxSizeMiB: 10, MaxFiles: 5},
		ModelsMode: ModeLegacy,
		ModelsFile: filepath.Join(filepath.Dir(abs), "models.yaml"),
		ModelsDoc: &ModelsDoc{Version: 1, Models: []DocModel{{ID: "tiny", Path: `%LOCALLM_TEST_DIR%\model.gguf`}},
			Implicit: &DocRuntime{ID: "llama", Kind: "llama", Dir: `%LOCALLM_TEST_DIR%`, Exe: "llama-server.exe", DefaultArgs: &defs}},
		Models:     []Model{{ID: "tiny", Base: "tiny", RT: spec, Path: dir + `\model.gguf`, Args: []string{}}},
		Runtimes:   []Runtime{rt},
		DocVersion: 1,
	}
	if !reflect.DeepEqual(*c, want) {
		t.Fatalf("got  %+v\nwant %+v", *c, want)
	}
}

func TestLoadFullKeepsOrderAndContextLength(t *testing.T) {
	testEnv(t)
	c, err := Load(fixture("valid_full.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ModelIDs(); !reflect.DeepEqual(got, []string{"zeta", "alpha", "mid"}) {
		t.Fatalf("order %v", got)
	}
	ctx := map[string]int{}
	for _, m := range c.Models {
		ctx[m.ID] = m.ContextLength
	}
	if !reflect.DeepEqual(ctx, map[string]int{"zeta": 8192, "alpha": 4096, "mid": 0}) {
		t.Fatalf("context_length %v", ctx)
	}
	if c.Swap.SwapCooldown != 0 || c.Swap.FailedTTL != 0 || c.Server.Listen != "127.0.0.2:18080" || c.Vram.Source != "none" {
		t.Fatalf("explicit values not applied: %+v", c)
	}
}

func TestSpacesAndPercentLiteral(t *testing.T) {
	dir := testEnv(t)
	c, err := Load(fixture("valid_space_in_path.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Models[0].Path != dir+`\dir with space\model.gguf` {
		t.Fatalf("path %q", c.Models[0].Path)
	}
	c, err = Load(fixture("valid_percent_literal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Models[0].Args[1] != "p%q" {
		t.Fatalf("args %q", c.Models[0].Args)
	}
}

func TestArgvOrder(t *testing.T) {
	c := &Config{Llama: Llama{ServerExe: `C:\llama\llama-server.exe`, Port: 8081, DefaultArgs: []string{"-ngl", "99"}}}
	m := Model{ID: "g", Path: `C:\m\a b.gguf`, Args: []string{"-c", "16384"}}
	want := []string{`C:\llama\llama-server.exe`, "-ngl", "99", "-c", "16384", "-m", `C:\m\a b.gguf`, "--host", "127.0.0.1", "--port", "8081"}
	if got := c.Argv(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv %q", got)
	}
}

func TestModelLookup(t *testing.T) {
	c := &Config{Models: []Model{{ID: "a"}, {ID: "B"}}}
	if _, ok := c.Model("a"); !ok {
		t.Fatal("a not found")
	}
	if _, ok := c.Model("b"); ok {
		t.Fatal("lookup must be case-sensitive")
	}
}

// TestExampleConfigLoads — примеры версии 2 собираются в каталог без предупреждений. Тест герметичный (ПР4 плана v3):
// примеры копируются во временный каталог, корень C:\ в их тексте заменяется на <tmp>\C\, а заглушки создаются только
// для списка ниже. Опечатка в пути примера даёт путь вне списка — файла нет, и тест падает.
func TestExampleConfigLoads(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir) // ключи, state.json и журналы из примера раскрываются во временный каталог
	root := filepath.Join(dir, "C") + `\`
	testutil.StubFile(t, root+`llama\llama-server.exe`)
	for _, m := range []string{
		`models\unsloth--Qwen3.8-27B-GGUF\Qwen3.8-27B-UD-IQ3_XXS.gguf`,
		`models\google-- gemma-4-26B-q4-0-it-GGUF\gemma-4-26B_q4_0-it.gguf`,
		`models\LiquidAI--LFM2.5-2.6B-GGUF\LFM2.5-2.6B-QAD-Q4_0.gguf`,
	} {
		testutil.GGUF(t, root+m, "llama", "", 0)
	}
	testutil.GGUF(t, root+`models\google-- gemma-4-26B-q4-0-it-GGUF\mmproj-gemma-4-26B-A4B-it-Q8_0.gguf`, "clip", "", 0)
	testutil.FakeStrata(t, root+`Strata-QFN`,
		testutil.WithFakeStrataRunConfig("strata-iq3_xxs.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  root + `Strata-QFN\packs\t\tokenizer`,
			"model_name": "qwen3.8-flash-next",
			"args":       []string{"--max-context", "65536"},
			"vision":     map[string]any{},
		}))
	testutil.FakeStrata(t, root+`Strata-Q4`,
		testutil.WithFakeStrataRunConfig("strata-qwen4-35b-a3b-ud-q4_k_xl.json", map[string]any{
			"exe":        "component:strata-q4-lite",
			"tokenizer":  root + `Strata-Q4\packs\t\tokenizer`,
			"model_name": "qwen4",
			"args":       []string{"--max-context", "131072"},
		}))
	if err := os.MkdirAll(root+`Strata-Q4\russian`, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+`Strata-Q4\russian\bias-soft-cyrillic.json`, []byte(`[[100,-2.5],[101,-3.0]]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+`Strata-Q4\russian\ban-cjk.json`, []byte(`[[200,false],[201,false]]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{"locallm.example.yaml": "locallm.yaml", "models.example.yaml": "models.yaml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", src))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(data), `C:\`, root)
		if err := os.WriteFile(filepath.Join(dir, dst), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Load(filepath.Join(dir, "locallm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ModelsMode != ModeFile {
		t.Fatalf("mode=%q want %q", c.ModelsMode, ModeFile)
	}
	if c.DocVersion != 2 {
		t.Fatalf("doc version=%d want 2", c.DocVersion)
	}
	canon := func(rel string) string {
		t.Helper()
		p, err := Canonical(root + rel)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	wantRuntimes := []struct {
		id, kind, dir string
		modelsDirs    []string
	}{
		{"llama", KindLlama, canon("llama"), []string{canon("models")}},
		{"strata-qfn", KindStrata, canon("Strata-QFN"), []string{canon("Strata-QFN")}},
		{"strata-q4", KindStrata, canon("Strata-Q4"), []string{canon("Strata-Q4")}},
	}
	if len(c.Runtimes) != len(wantRuntimes) {
		t.Fatalf("runtimes=%+v want %d", c.Runtimes, len(wantRuntimes))
	}
	for i, wr := range wantRuntimes {
		r := c.Runtimes[i]
		if r.ID != wr.id || r.Kind != wr.kind || !strings.EqualFold(r.Dir, wr.dir) || !r.Available || !reflect.DeepEqual(r.ModelsDirs, wr.modelsDirs) {
			t.Fatalf("runtime[%d]=%+v want %+v", i, r, wr)
		}
	}
	wantClientIDs := []string{
		"qwen-coder", "qwen-coder-long", "gemma", "tiny",
		"qfn", "qfn-128k",
		"qwen4", "qwen4-ru-soft", "qwen4-ru",
		"qwen4-128k", "qwen4-128k-ru-soft", "qwen4-128k-ru",
		"qwen4-400k", "qwen4-400k-ru-soft", "qwen4-400k-ru",
	}
	if got := c.ClientIDs(); !reflect.DeepEqual(got, wantClientIDs) {
		t.Fatalf("client ids=%v want %v", got, wantClientIDs)
	}
	wantCtx := map[string]int{
		"qwen-coder":      32768,
		"qwen-coder-long": 65536,
		"gemma":           16384,
		"tiny":            0,
		"qfn":             65536,
		"qfn-128k":        131072,
		"qwen4":           262144,
		"qwen4-128k":      131072,
		"qwen4-400k":      409600,
	}
	for id, want := range wantCtx {
		m, ok := c.Model(id)
		if !ok {
			t.Fatalf("model %q missing", id)
		}
		if m.ContextLength != want {
			t.Fatalf("%s context_length=%d want %d", id, m.ContextLength, want)
		}
	}
	if len(c.Warnings) != 0 {
		t.Fatalf("warnings: %q", c.Warnings)
	}
	wantModelWarn := map[string][]string{"qfn": {"context_not_pinned"}}
	if !reflect.DeepEqual(c.ModelWarnings, wantModelWarn) {
		t.Fatalf("model warnings: %v want %v", c.ModelWarnings, wantModelWarn)
	}
}

// TestExampleV1FixtureLoads — совместимость v1: прежние проверки TestExampleConfigLoads на копиях примеров версии 1
// из testdata.
func TestExampleV1FixtureLoads(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	root := filepath.Join(dir, "C") + `\`
	testutil.StubFile(t, root+`llama\llama-server.exe`)
	for _, m := range []string{
		`models\unsloth--Qwen3.8-27B-GGUF\Qwen3.8-27B-UD-IQ3_XXS.gguf`,
		`models\google-- gemma-4-26B-q4-0-it-GGUF\gemma-4-26B_q4_0-it.gguf`,
		`models\LiquidAI--LFM2.5-2.6B-GGUF\LFM2.5-2.6B-QAD-Q4_0.gguf`,
	} {
		testutil.GGUF(t, root+m, "llama", "", 0)
	}
	testutil.GGUF(t, root+`models\google-- gemma-4-26B-q4-0-it-GGUF\mmproj-gemma-4-26B-A4B-it-Q8_0.gguf`, "clip", "", 0)
	for src, dst := range map[string]string{"locallm.v1.example.yaml": "locallm.yaml", "models.v1.example.yaml": "models.yaml"} {
		data, err := os.ReadFile(filepath.Join("testdata", src))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(data), `C:\`, root)
		if err := os.WriteFile(filepath.Join(dir, dst), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Load(filepath.Join(dir, "locallm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ModelsMode != ModeFile {
		t.Fatalf("mode=%q want %q", c.ModelsMode, ModeFile)
	}
	if c.DocVersion != 1 {
		t.Fatalf("doc version=%d want 1", c.DocVersion)
	}
	if got, want := c.ModelIDs(), []string{"qwen-coder", "qwen-coder-long", "gemma", "tiny"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog=%v want %v", got, want)
	}
	if m, _ := c.Model("qwen-coder-long"); m.ContextLength != 65536 {
		t.Fatalf("qwen-coder-long context_length=%d want 65536", m.ContextLength)
	}
	wantDir, err := Canonical(root + "models")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ModelsDirs) != 1 || !strings.EqualFold(c.ModelsDirs[0], wantDir) {
		t.Fatalf("models_dirs=%q want [%s]", c.ModelsDirs, wantDir)
	}
	if len(c.Warnings) != 0 {
		t.Fatalf("warnings: %q", c.Warnings)
	}
}

func TestDefaultConfigPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	if got, want := DefaultConfigPath(), filepath.Join(dir, "locallm", "locallm.yaml"); got != want {
		t.Fatalf("config path=%q want=%q", got, want)
	}
}

func loadText(t *testing.T, text string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestExplicitEmptyDefaultArgs(t *testing.T) {
	testEnv(t)
	text := "llama:\n  server_exe: '%LOCALLM_TEST_DIR%\\llama-server.exe'\n  default_args: []\nmodels:\n  tiny:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n"
	c, err := loadText(t, text)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Llama.DefaultArgs) != 0 || c.Models[0].ContextLength != 0 {
		t.Fatalf("explicit empty arguments must replace defaults: %+v", c)
	}
}

func TestContextLengthUsesLastFlag(t *testing.T) {
	testEnv(t)
	for _, tc := range []struct {
		name, args string
		want       int
	}{
		{"inherited", "[]", 4096},
		{"model overrides defaults", "['--ctx-size', '8192']", 8192},
		{"last flag wins", "['--ctx-size', '8192', '-c', '16384']", 16384},
		{"underscore spelling", "['--ctx_size', '8192']", 8192},
		{"underscore spelling then short", "['--ctx_size', '8192', '-c', '16384']", 16384},
		{"zero means unknown", "['-c', '0']", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "llama:\n  server_exe: '%LOCALLM_TEST_DIR%\\llama-server.exe'\n  default_args: ['-c', '4096']\nmodels:\n  tiny:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    args: " + tc.args + "\n"
			c, err := loadText(t, text)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Models[0].ContextLength; got != tc.want {
				t.Fatalf("context length=%d want=%d", got, tc.want)
			}
		})
	}
}

func TestLoadAggregatesYAMLandValidationErrors(t *testing.T) {
	testEnv(t)
	text := "llama:\n  server_exe: '%LOCALLM_TEST_DIR%\\llama-server.exe'\n  typo: true\n  load_timeout: 300\n  port: 80\nlogging:\n  level: verbose\nmodels:\n  tiny:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    argz: []\n"
	c, err := loadText(t, text)
	if c != nil || err == nil {
		t.Fatalf("invalid config must return no usable configuration: config=%v err=%v", c, err)
	}
	for _, want := range []string{"typo", "has no unit", "llama.port", "logging.level", "argz"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("combined error does not mention %q: %v", want, err)
		}
	}
}

// Неявный models_file считается от файла конфига, даже если его путь относительный и содержит '%'.
func TestModelsFileDefaultUsesConfigDirectory(t *testing.T) {
	testEnv(t)
	dir := filepath.Join(t.TempDir(), "100%")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "locallm.yaml")
	if err := os.WriteFile(p, []byte(serverText("", "")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(dir))
	c, err := Load(filepath.Join("100%", "locallm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ModelsFile != filepath.Join(dir, "models.yaml") || c.Path != filepath.Join("100%", "locallm.yaml") {
		t.Fatalf("models_file %q, config path %q", c.ModelsFile, c.Path)
	}
}
