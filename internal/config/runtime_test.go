//go:build windows

package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// touch создаёт пустой файл (и каталоги до него).
func touch(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeStrataDir — раскладка установки Strata (как fakeStrata в internal/runtime/kinds): terminal\<версия>\{python\
// python.exe, serve\server.py, VERSION} и junction terminal\current на папку версии.
func fakeStrataDir(t *testing.T, root string) string {
	t.Helper()
	ver := filepath.Join(root, "terminal", "0.1.75.2")
	touch(t, filepath.Join(ver, "python", "python.exe"))
	touch(t, filepath.Join(ver, "serve", "server.py"))
	if err := os.WriteFile(filepath.Join(ver, "VERSION"), []byte("0.1.75.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(root, "terminal", "current"), ver)
	return root
}

// runConfig пишет run-конфиг Strata с args и, если vision, объектом vision.
func runConfig(t *testing.T, p string, args []string, vision bool) string {
	t.Helper()
	cfg := map[string]any{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "m", "args": args}
	if vision {
		cfg["vision"] = map[string]any{}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// loadWith пишет locallm.yaml (текст locallm) и, если models не пуст, models.yaml рядом; возвращает Load.
func loadWith(t *testing.T, locallm, models string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	if models != "" {
		if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(models), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "locallm.yaml")
	if err := os.WriteFile(p, []byte(locallm), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func canon(t *testing.T, p string) string {
	t.Helper()
	c, err := Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func q(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// K1 §15.2: схема версии 2 — runtimes по порядку файла, runtime модели, variants (F3), ошибки схемы.
func TestK1DocV2Schema(t *testing.T) {
	text := `version: 2
runtimes:
  llama:
    kind: llama
    dir: 'C:\llama'
    models_dirs: ['C:\models', 'D:\Models']
    default_args: ['-ngl', '99']
  b:
    kind: llama
    dir: 'C:\b'
    exe: 'srv.exe'
    default_args: []
  qfn:
    kind: strata
    dir: 'C:\Strata-QFN'
models:
  q:
    runtime: llama
    path: 'C:\models\q.gguf'
    args: ['-c', '4096']
  f:
    runtime: qfn
    path: 'C:\Strata-QFN\install\f.json'
    profiles:
      128k: ['--max-context', '131072']
    variants:
      ru-soft: {logit_bias_file: 'C:\Strata-QFN\russian\soft.json'}
      ru: {logit_bias_file: 'C:\Strata-QFN\russian\ban.json'}
`
	want := &ModelsDoc{Version: 2, Runtimes: []DocRuntime{
		{ID: "llama", Kind: "llama", Dir: `C:\llama`, ModelsDirs: []string{`C:\models`, `D:\Models`}, DefaultArgs: &[]string{"-ngl", "99"}},
		{ID: "b", Kind: "llama", Dir: `C:\b`, Exe: "srv.exe", DefaultArgs: &[]string{}},
		{ID: "qfn", Kind: "strata", Dir: `C:\Strata-QFN`},
	}, Models: []DocModel{
		{ID: "q", Runtime: "llama", Path: `C:\models\q.gguf`, Args: []string{"-c", "4096"}},
		{ID: "f", Runtime: "qfn", Path: `C:\Strata-QFN\install\f.json`, Profiles: []DocProfile{{Name: "128k", Args: []string{"--max-context", "131072"}}},
			Variants: []DocVariant{{Name: "ru-soft", LogitBiasFile: `C:\Strata-QFN\russian\soft.json`}, {Name: "ru", LogitBiasFile: `C:\Strata-QFN\russian\ban.json`}}},
	}}
	doc, errs := ParseModels([]byte(text))
	if errs != nil || !reflect.DeepEqual(doc, want) {
		t.Fatalf("doc %+v errs %v", doc, errs)
	}
	for _, text := range []string{"version: 2\n", "version: 2\nruntimes: {}\nmodels: {}\n", "version: 2\nruntimes:\nmodels:\n"} {
		if doc, errs := ParseModels([]byte(text)); errs != nil || !reflect.DeepEqual(doc, &ModelsDoc{Version: 2}) {
			t.Errorf("%q: doc %+v errs %v", text, doc, errs)
		}
	}
	for _, tc := range []struct{ name, text, want string }{
		{"runtimes in version 1", "version: 1\nruntimes: {}\n", "runtimes (line 2): only in version 2"},
		{"runtime key in version 1", "version: 1\nmodels:\n  a:\n    runtime: l\n    path: x\n", `models.a (line 4): unknown key "runtime"`},
		{"model without runtime", "version: 2\nmodels:\n  a:\n    path: x\n", "models.a (line 3): runtime is required in version 2"},
		{"unknown model key", "version: 2\nmodels:\n  a:\n    runtime: l\n    path: x\n    foo: {}\n", `models.a (line 6): unknown key "foo"`},
		{"runtimes not a mapping", "version: 2\nruntimes: [a]\n", "runtimes (line 2): must be a mapping of runtime name to settings"},
		{"runtime not a mapping", "version: 2\nruntimes:\n  a: x\n", "runtimes.a (line 3): must be a mapping with kind and dir"},
		{"duplicate runtime", "version: 2\nruntimes:\n  a:\n    kind: llama\n  a:\n    kind: llama\n", "runtimes.a (line 5): duplicate runtime name"},
		{"duplicate runtime key", "version: 2\nruntimes:\n  a:\n    kind: llama\n    kind: llama\n", `runtimes.a (line 5): duplicate key "kind"`},
		{"unknown runtime key", "version: 2\nruntimes:\n  a:\n    kind: llama\n    port: 1\n", `runtimes.a (line 5): unknown key "port"`},
		{"strata exe", "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: x\n    exe: a.exe\n", "runtimes.s.exe (line 6): only for kind llama"},
		{"strata default_args", "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: x\n    default_args: []\n", "runtimes.s.default_args (line 6): only for kind llama"},
		{"dir not a string", "version: 2\nruntimes:\n  a:\n    kind: llama\n    dir: [x]\n", "runtimes.a.dir (line 5): must be a string"},
		{"models_dirs not a list", "version: 2\nruntimes:\n  a:\n    kind: llama\n    models_dirs: x\n", "runtimes.a.models_dirs (line 5): must be a list of strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, errs := ParseModels([]byte(tc.text))
			if doc != nil || errs == nil {
				t.Fatalf("want errors, got doc %+v", doc)
			}
			if text := fmt.Sprint(errs); !strings.Contains(text, tc.want) {
				t.Fatalf("want %q in %s", tc.want, text)
			}
		})
	}
	// Правила раздела при сборке каталога (§5.1, §5.5 п. 16).
	dir := testEnv(t)
	head := "version: 2\nruntimes:\n"
	for _, tc := range []struct{ name, runtimes, want string }{
		{"bad kind", "  a:\n    kind: vllm\n    dir: " + q(dir) + "\n", "runtimes.a.kind: must be llama or strata"},
		{"no kind", "  a:\n    dir: " + q(dir) + "\n", "runtimes.a.kind: required"},
		{"no dir", "  a:\n    kind: llama\n", "runtimes.a.dir: required"},
		{"bad name", "  '-a':\n    kind: llama\n    dir: " + q(dir) + "\n", "runtimes.-a: invalid runtime name"},
		{"relative dir", "  a:\n    kind: llama\n    dir: 'llama'\n", "runtimes.a.dir: must be an absolute path to a folder on a local disk"},
		{"exe with separator", "  a:\n    kind: llama\n    dir: " + q(dir) + "\n    exe: 'x\\llama-server.exe'\n", "runtimes.a.exe: must be a file name in the runtime folder"},
		{"same folder twice", "  a:\n    kind: llama\n    dir: " + q(dir) + "\n  b:\n    kind: llama\n    dir: " + q(strings.ToUpper(dir)) + "\n",
			`runtimes.b.dir: the same folder is already used by runtime "a"`},
		{"strata UNC", "  s:\n    kind: strata\n    dir: '\\\\srv\\share\\Strata'\n", "runtimes.s.dir: must be an absolute path to a folder on a local disk"},
		{"prefix", "  a:\n    kind: llama\n    dir: '\\\\?\\" + dir + "'\n", "runtimes.a.dir: must be an absolute path to a folder on a local disk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadWith(t, "", head+tc.runtimes)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
	var many strings.Builder
	for i := range 17 {
		sub := filepath.Join(dir, fmt.Sprintf("l%d", i))
		touch(t, filepath.Join(sub, "llama-server.exe"))
		fmt.Fprintf(&many, "  l%d:\n    kind: llama\n    dir: %s\n", i, q(sub))
	}
	if _, err := loadWith(t, "", head+many.String()); err == nil || !strings.Contains(err.Error(), "runtimes: at most 16 runtimes") {
		t.Fatalf("17 runtimes: %v", err)
	}
}

// K2 §15.2, AC25: каталог и argv версии 1 байт в байт как у v2 (в том числе llama\.\llama-server.exe и путь через
// junction); после сохранения из панели runtimes.llama.dir — папка как записана, argv[0] — тот же путь.
func TestK2Version1Compat(t *testing.T) {
	dir := testEnv(t)
	touch(t, filepath.Join(dir, "llama", "llama-server.exe"))
	junction(t, filepath.Join(dir, "link"), filepath.Join(dir, "llama"))
	models := "version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    args: ['-c', '8192']\n    profiles:\n      p: ['-ctk', 'q8_0']\n"
	for _, tc := range []struct{ name, exe, wantDir string }{
		{"dot", dir + `\llama\.\llama-server.exe`, dir + `\llama\.`},
		{"junction", dir + `\link\llama-server.exe`, dir + `\link`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadWith(t, "llama:\n  server_exe: "+q(tc.exe)+"\n  default_args: ['-ngl', '99']\n", models)
			if err != nil {
				t.Fatal(err)
			}
			if c.DocVersion != 1 || len(c.Runtimes) != 1 || !c.Runtimes[0].Implicit {
				t.Fatalf("version %d runtimes %+v", c.DocVersion, c.Runtimes)
			}
			wantV2 := func(m Model) []string { // формула v2: Llama.ServerExe + Llama.DefaultArgs + args + хвост хоста
				v2 := *c
				m.RT = RuntimeSpec{}
				return v2.Argv(m)
			}
			for _, m := range c.Models {
				if got := c.Argv(m); !reflect.DeepEqual(got, wantV2(m)) || got[0] != tc.exe {
					t.Fatalf("%s: argv %q, v2 %q", m.ID, got, wantV2(m))
				}
				if m.RT.Dir != canon(t, filepath.Join(dir, "llama")) || m.RT.Argv0 != tc.exe {
					t.Fatalf("%s: RT %+v", m.ID, m.RT)
				}
			}
			// Сохранение из панели: тело без runtimes (5a берёт неявный рантайм), файл версии 2.
			doc := c.ModelsDoc.clone()
			doc.Implicit, doc.Version = nil, 0
			if errs := CompleteV2Form(c.ModelsDoc, doc); errs != nil {
				t.Fatal(errs)
			}
			n, ferrs := c.WithModels(doc)
			if ferrs != nil {
				t.Fatal(ferrs)
			}
			data := EncodeModels(n.ModelsDoc)
			if !strings.Contains(string(data), "  llama:\n    kind: llama\n    dir: "+q(tc.wantDir)+"\n    default_args: ['-ngl', '99']\n") {
				t.Fatalf("file:\n%s", data)
			}
			saved, errs := c.WithModelsFile(data, true)
			if errs != nil {
				t.Fatal(errs)
			}
			if saved.DocVersion != 2 || len(saved.Models) != len(c.Models) {
				t.Fatalf("saved %+v", saved)
			}
			for i, m := range saved.Models {
				if got, want := saved.Argv(m), c.Argv(c.Models[i]); !reflect.DeepEqual(got, want) || got[0] != tc.wantDir+`\llama-server.exe` {
					t.Fatalf("after save %s: argv %q, before %q", m.ID, got, want)
				}
			}
		})
	}
}

// K3 §15.2: без llama.server_exe хост стартует без файла моделей и с пустым файлом версии 1; модель версии 1 требует
// server_exe; документ версии 2 его не требует.
func TestK3NoServerExe(t *testing.T) {
	dir := testEnv(t)
	for _, models := range []string{"", "version: 1\n", "version: 1\nmodels: {}\n"} {
		c, err := loadWith(t, "", models)
		if err != nil || len(c.Models) != 0 || len(c.Runtimes) != 0 || c.DocVersion != 1 || c.ModelsDoc.Implicit != nil {
			t.Fatalf("%q: %v %+v", models, err, c)
		}
	}
	if _, err := loadWith(t, "", "version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n"); err == nil ||
		!strings.Contains(err.Error(), "llama.server_exe: required") {
		t.Fatalf("v1 model without server_exe: %v", err)
	}
	c, err := loadWith(t, "", "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: "+q(dir)+"\nmodels:\n  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n")
	if err != nil || len(c.Models) != 1 || c.Models[0].RT.Argv0 != dir+`\llama-server.exe` {
		t.Fatalf("v2: %v %+v", err, c)
	}
	// Пустой документ версии 1 без server_exe: «Применить файл» и PUT без runtime — 422 по полю модели.
	if _, errs := c.WithModelsFile([]byte("version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n"), true); !reflect.DeepEqual(errs, []FieldError{{"llama.server_exe", "required"}}) {
		t.Fatalf("apply v1 without server_exe: %+v", errs)
	}
}

// K4 §15.2: документ версии 2 при заданных llama.server_exe, llama.default_args, models_dirs — по предупреждению на
// ключ, значения не используются.
func TestK4V2IgnoresLegacyKeys(t *testing.T) {
	dir := testEnv(t)
	touch(t, filepath.Join(dir, "l2", "llama-server.exe"))
	c, err := loadWith(t, "llama:\n  server_exe: '%LOCALLM_TEST_DIR%\\llama-server.exe'\n  default_args: ['-c', '4096']\nmodels_dirs: ['%LOCALLM_TEST_DIR%']\n",
		"version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: "+q(filepath.Join(dir, "l2"))+"\nmodels:\n  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"llama.server_exe is not used: runtimes are described in models.yaml (version 2)",
		"llama.default_args is not used: runtimes are described in models.yaml (version 2)",
		"models_dirs is not used: runtimes are described in models.yaml (version 2)",
	}
	if !reflect.DeepEqual(c.Warnings, want) {
		t.Fatalf("warnings %q", c.Warnings)
	}
	wantArgv := append(append([]string{filepath.Join(dir, "l2") + `\llama-server.exe`}, defaultArgs...),
		"-m", dir+`\model.gguf`, "--host", "127.0.0.1", "--port", "8081")
	if got := c.Argv(c.Models[0]); !reflect.DeepEqual(got, wantArgv) {
		t.Fatalf("argv %q", got)
	}
	if len(c.Runtimes) != 1 || c.Runtimes[0].Implicit || c.Runtimes[0].ModelsDirs != nil {
		t.Fatalf("runtimes %+v", c.Runtimes)
	}
}

// K5 §15.2: привязка модели — каждое имя запуска получает RT своего рантайма; несуществующий рантайм — ошибка поля.
func TestK5Binding(t *testing.T) {
	dir := testEnv(t)
	touch(t, filepath.Join(dir, "a", "llama-server.exe"))
	touch(t, filepath.Join(dir, "b", "srv.exe"))
	text := "version: 2\nruntimes:\n  a:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%\\a'\n  b:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%\\b\\'\n    exe: srv.exe\n    default_args: ['-ngl', '1']\n" +
		"models:\n  x:\n    runtime: a\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n  y:\n    runtime: b\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    profiles:\n      p: ['-c', '512']\n"
	c, err := loadWith(t, "", text)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ id, rt, argv0 string }
	var got []row
	for _, m := range c.Models {
		got = append(got, row{m.ID, m.RT.ID, c.Argv(m)[0]})
	}
	want := []row{{"x", "a", dir + `\a\llama-server.exe`}, {"y", "b", dir + `\b\srv.exe`}, {"y-p", "b", dir + `\b\srv.exe`}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog %+v", got)
	}
	if m, _ := c.Model("y-p"); !reflect.DeepEqual(c.Argv(m)[1:5], []string{"-ngl", "1", "-c", "512"}) || m.RT.Dir != canon(t, filepath.Join(dir, "b")) {
		t.Fatalf("y-p %+v", m)
	}
	if _, err := loadWith(t, "", strings.Replace(text, "runtime: b", "runtime: ghost", 1)); err == nil ||
		!strings.Contains(err.Error(), "models.y.runtime: runtime is not defined in runtimes") || strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown runtime: %v", err)
	}
	doc := &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: dir + `\a`}},
		Models: []DocModel{{ID: "x", Runtime: "zz", Path: dir + `\model.gguf`}}}
	if _, errs := (&Config{}).WithModels(doc); !reflect.DeepEqual(errs, []FieldError{{"models[0].runtime", "runtime is not defined in runtimes"}}) {
		t.Fatalf("API: %+v", errs)
	}
}

// K6 §15.2: модели недоступного рантайма остаются в каталоге, RT.Available == false; файлы моделей не проверяются.
func TestK6UnavailableRuntime(t *testing.T) {
	dir := testEnv(t)
	c, err := loadWith(t, "", "version: 2\nruntimes:\n  gone:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%\\gone'\n  s:\n    kind: strata\n    dir: '%LOCALLM_TEST_DIR%'\n"+
		"models:\n  m:\n    runtime: gone\n    path: '%LOCALLM_TEST_DIR%\\nope.gguf'\n    args: ['-c', '2048']\n    profiles:\n      p: ['-c', '4096']\n"+
		"  f:\n    runtime: s\n    path: '%LOCALLM_TEST_DIR%\\nope.json'\n")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.ModelIDs(), []string{"m", "m-p", "f"}) {
		t.Fatalf("catalog %v", c.ModelIDs())
	}
	for _, m := range c.Models {
		if m.RT.Available || ReadsGGUF(m) {
			t.Fatalf("%s: RT %+v", m.ID, m.RT)
		}
	}
	if m, _ := c.Model("m-p"); m.RT.Problem != "folder does not exist" || m.ContextLength != 4096 || m.Path != dir+`\nope.gguf` {
		t.Fatalf("m-p %+v", m)
	}
	wantWarn := []string{`runtime "gone" is not available: folder does not exist`,
		`runtime "s" is not available: ` + filepath.Join("terminal", "current", "python", "python.exe") + " not found in the runtime folder"}
	if !reflect.DeepEqual(c.Warnings, wantWarn) {
		t.Fatalf("warnings %q", c.Warnings)
	}
	if r, ok := c.Runtime("gone"); !ok || r.Available || r.Dir != filepath.Join(dir, "gone") {
		t.Fatalf("runtime %+v", r)
	}
}

// K7 §15.2: папки моделей рантайма — по умолчанию [] у llama и [dir] у strata, правила корней v2.
func TestK7RuntimeModelsDirs(t *testing.T) {
	dir := testEnv(t)
	fakeStrataDir(t, filepath.Join(dir, "s"))
	os.MkdirAll(filepath.Join(dir, "r1"), 0o755)
	junction(t, filepath.Join(dir, "rj"), filepath.Join(dir, "r1"))
	c, err := loadWith(t, "", "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%'\n  s:\n    kind: strata\n    dir: '%LOCALLM_TEST_DIR%\\s'\n"+
		"  l2:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%\\s'\n    models_dirs: ['%LOCALLM_TEST_DIR%\\rj', '%LOCALLM_TEST_DIR%\\missing']\n")
	if err != nil {
		t.Fatal(err)
	}
	l, _ := c.Runtime("l")
	s, _ := c.Runtime("s")
	l2, _ := c.Runtime("l2")
	if l.ModelsDirs != nil || !reflect.DeepEqual(s.ModelsDirs, []string{canon(t, filepath.Join(dir, "s"))}) ||
		!reflect.DeepEqual(l2.ModelsDirs, []string{canon(t, filepath.Join(dir, "r1"))}) {
		t.Fatalf("l %q s %q l2 %q", l.ModelsDirs, s.ModelsDirs, l2.ModelsDirs)
	}
	if !reflect.DeepEqual(c.Warnings, []string{"runtimes.l2.models_dirs[1]: directory does not exist or is not available; skipped",
		`runtime "l2" is not available: llama-server.exe not found in the runtime folder`}) &&
		!reflect.DeepEqual(c.Warnings, []string{`runtime "l2" is not available: llama-server.exe not found in the runtime folder`,
			"runtimes.l2.models_dirs[1]: directory does not exist or is not available; skipped"}) {
		t.Fatalf("warnings %q", c.Warnings)
	}
	head := "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%'\n    models_dirs: "
	for _, tc := range []struct{ dirs, want string }{
		{"['models']", `runtimes.l.models_dirs[0]: "models" must be an absolute path`},
		{"['%LOCALLM_TEST_DIR%\\model.gguf']", "runtimes.l.models_dirs[0]: " + fmt.Sprintf("%q", dir+`\model.gguf`) + " is not a directory"},
		{"[" + strings.TrimSuffix(strings.Repeat("'%LOCALLM_TEST_DIR%', ", 17), ", ") + "]", "runtimes.l.models_dirs: at most 16 entries"},
	} {
		if _, err := loadWith(t, "", head+tc.dirs+"\n"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.dirs, tc.want, err)
		}
	}
}

// panelEnv — папки для правил панели: рантаймы llama l1, l2, рантайм strata s; корни r1, r2; файлы вне корней.
type panelEnv struct {
	base, l1, l2, s, r1, r2, out      string
	p, xjson, a1, b1, a2, b2, mm2, rc string
	c                                 *Config
}

func newPanelEnv(t *testing.T) panelEnv {
	t.Helper()
	base := t.TempDir()
	e := panelEnv{base: base, l1: filepath.Join(base, "l1"), l2: filepath.Join(base, "l2"), s: filepath.Join(base, "s"),
		r1: filepath.Join(base, "r1"), r2: filepath.Join(base, "r2"), out: filepath.Join(base, "out")}
	touch(t, filepath.Join(e.l1, "llama-server.exe"))
	touch(t, filepath.Join(e.l2, "llama-server.exe"))
	fakeStrataDir(t, e.s)
	e.rc = runConfig(t, filepath.Join(e.s, "install", "m.json"), []string{"--max-context", "8192"}, false)
	e.p = touch(t, filepath.Join(e.out, "x.gguf"))
	e.xjson = runConfig(t, filepath.Join(e.out, "x.json"), []string{"--max-context", "8192"}, false)
	e.a1 = touch(t, filepath.Join(e.r1, "a.gguf"))
	e.b1 = touch(t, filepath.Join(e.r1, "b.gguf"))
	e.a2 = touch(t, filepath.Join(e.r2, "a.gguf"))
	e.b2 = touch(t, filepath.Join(e.r2, "b.gguf"))
	e.mm2 = touch(t, filepath.Join(e.r2, "mm.gguf"))
	e.c = &Config{}
	return e
}

// refDoc — опорный документ версии 2: l1 (корни r1, r2), l2 (корень r2), s (strata, корень по умолчанию).
func (e panelEnv) refDoc(models ...DocModel) *ModelsDoc {
	return &ModelsDoc{Version: 2, Runtimes: []DocRuntime{
		{ID: "l1", Kind: "llama", Dir: e.l1, ModelsDirs: []string{e.r1, e.r2}},
		{ID: "l2", Kind: "llama", Dir: e.l2, ModelsDirs: []string{e.r2}},
		{ID: "s", Kind: "strata", Dir: e.s},
	}, Models: models}
}

// body — документ тела PUT после шага 5a: копия ref без Version, RuntimesSet = true.
func body(ref *ModelsDoc) *ModelsDoc {
	d := ref.clone()
	d.Version, d.RuntimesSet = 0, true
	return d
}

// K8 §15.2: PV9, PV11, PV12 по отдельности; ручной файл с любыми флагами движка, кроме параллельности, загружается.
func TestK8PanelRulesV2Form(t *testing.T) {
	e := newPanelEnv(t)
	ref := e.refDoc()
	t.Run("PV9", func(t *testing.T) {
		d := body(ref)
		if !SameRuntimes(ref, d) {
			t.Fatal("unchanged runtimes differ")
		}
		d.Runtimes[1].ModelsDirs = []string{e.r1}
		if SameRuntimes(ref, d) {
			t.Fatal("changed models_dirs are the same")
		}
	})
	t.Run("PV11", func(t *testing.T) {
		d := body(ref)
		d.Models = []DocModel{{ID: "in", Runtime: "s", Path: e.rc}, {ID: "out", Runtime: "s", Path: e.xjson}}
		if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, []FieldError{{"models[1].path", msgPanelOutside}}) {
			t.Fatalf("errs %+v", errs)
		}
	})
	t.Run("PV11 inside host run dir refused", func(t *testing.T) {
		hostCfg := filepath.Join(e.base, "locallm.yaml")
		runSub := filepath.Join(e.base, "run", "m-41")
		inRunCfg := runConfig(t, filepath.Join(runSub, "config.json"), []string{"--max-context", "8192"}, false)
		inRunShared := runConfig(t, filepath.Join(runSub, "config.shared-settings.json"), []string{"--max-context", "8192"}, false)
		inRunBias := filepath.Join(runSub, "bias.json")
		if err := os.WriteFile(inRunBias, []byte(`[[1,false]]`), 0o600); err != nil {
			t.Fatal(err)
		}
		d := body(ref)
		d.Runtimes[2].ModelsDirs = []string{e.s, filepath.Join(e.base, "run")}
		d.Models = []DocModel{
			{ID: "c", Runtime: "s", Path: inRunCfg},
			{ID: "sh", Runtime: "s", Path: inRunShared, Variants: []DocVariant{{Name: "v", LogitBiasFile: inRunBias}}},
		}
		// Отказ даёт проверка каталога (catalog), которую PUT проходит через WithModels сразу после CheckPanel.
		cWithPath := &Config{Path: hostCfg}
		if errs := CheckPanel(cWithPath, ref, d); errs != nil {
			t.Fatalf("CheckPanel errs %+v, want none (the run directory is checked by WithModels)", errs)
		}
		want := []FieldError{
			{"models[0].path", MsgHostDirFile},
			{"models[1].path", MsgHostDirFile},
			{"models[1].variants[0].logit_bias_file", MsgHostDirFile},
		}
		if n, errs := cWithPath.WithModels(d); n != nil || !reflect.DeepEqual(errs, want) {
			t.Fatalf("WithModels n=%v errs %+v, want %+v", n, errs, want)
		}
	})
	t.Run("WithModelsFile and Load refuse source inside host run dir", func(t *testing.T) {
		hostCfg := filepath.Join(e.base, "locallm.yaml")
		modelsPath := filepath.Join(e.base, "models.yaml")
		if err := os.WriteFile(hostCfg, []byte("models_file: "+q(modelsPath)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runSub := filepath.Join(e.base, "run", "m-42")
		inRunCfg := runConfig(t, filepath.Join(runSub, "config.json"), []string{"--max-context", "8192"}, false)
		inRunShared := runConfig(t, filepath.Join(runSub, "config.shared-settings.json"), []string{"--max-context", "8192"}, false)
		inRunBias := filepath.Join(runSub, "bias.json")
		biasBytes := []byte(`[[1,false]]`)
		if err := os.WriteFile(inRunBias, biasBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		cfgOrig, err := os.ReadFile(inRunCfg)
		if err != nil {
			t.Fatal(err)
		}
		sharedOrig, err := os.ReadFile(inRunShared)
		if err != nil {
			t.Fatal(err)
		}

		validYAML := "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: " + q(e.s) + "\nmodels:\n  ok:\n    runtime: s\n    path: " + q(e.rc) + "\n"
		if err := os.WriteFile(modelsPath, []byte(validYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(hostCfg)
		if err != nil {
			t.Fatalf("Load valid: %v", err)
		}

		badRunCfg := "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: " + q(e.s) + "\nmodels:\n  b:\n    runtime: s\n    path: " + q(e.rc) + "\n  a:\n    runtime: s\n    path: " + q(inRunCfg) + "\n"
		if n, errs := loaded.WithModelsFile([]byte(badRunCfg), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{"models.a.path", MsgHostDirFile}}) {
			t.Fatalf("WithModelsFile run config in run: n=%v errs=%+v", n, errs)
		}
		badShared := strings.Replace(badRunCfg, q(inRunCfg), q(inRunShared), 1)
		if n, errs := loaded.WithModelsFile([]byte(badShared), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{"models.a.path", MsgHostDirFile}}) {
			t.Fatalf("WithModelsFile shared-settings in run: n=%v errs=%+v", n, errs)
		}
		badBias := "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: " + q(e.s) + "\nmodels:\n  a:\n    runtime: s\n    path: " + q(e.rc) + "\n    variants:\n      v: {logit_bias_file: " + q(inRunBias) + "}\n"
		if n, errs := loaded.WithModelsFile([]byte(badBias), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{"models.a.variants.v.logit_bias_file", MsgHostDirFile}}) {
			t.Fatalf("WithModelsFile bias in run: n=%v errs=%+v", n, errs)
		}

		// Load at startup refuses too.
		if err := os.WriteFile(modelsPath, []byte(badRunCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(hostCfg); err == nil || !strings.Contains(err.Error(), MsgHostDirFile) {
			t.Fatalf("Load run config in run: %v", err)
		}
		if err := os.WriteFile(modelsPath, []byte(badBias), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(hostCfg); err == nil || !strings.Contains(err.Error(), MsgHostDirFile) {
			t.Fatalf("Load bias in run: %v", err)
		}

		// Source files intact.
		if got, err := os.ReadFile(inRunCfg); err != nil || string(got) != string(cfgOrig) {
			t.Fatalf("config.json modified: err=%v", err)
		}
		if got, err := os.ReadFile(inRunShared); err != nil || string(got) != string(sharedOrig) {
			t.Fatalf("config.shared-settings.json modified: err=%v", err)
		}
		if got, err := os.ReadFile(inRunBias); err != nil || string(got) != string(biasBytes) {
			t.Fatalf("bias.json modified: err=%v", err)
		}
	})
	t.Run("PV11 inside host run dir via SMB share refused", func(t *testing.T) {
		hostCfg := filepath.Join(e.base, "locallm.yaml")
		localRun := filepath.Join(e.base, "run")
		runSub := filepath.Join(localRun, "m-41")
		inRunCfg := runConfig(t, filepath.Join(runSub, "config.json"), []string{"--max-context", "8192"}, false)
		inRunShared := runConfig(t, filepath.Join(runSub, "config.shared-settings.json"), []string{"--max-context", "8192"}, false)
		vol := filepath.VolumeName(localRun)
		if len(vol) != 2 || vol[1] != ':' {
			t.Skipf("non-drive path %q", localRun)
		}
		uncRun := `\\localhost\` + strings.Replace(localRun, ":", "$", 1)
		uncCfg := filepath.Join(uncRun, "m-41", "config.json")
		uncShared := filepath.Join(uncRun, "m-41", "config.shared-settings.json")
		if _, err := os.Stat(uncCfg); err != nil {
			t.Skipf("no access to the administrative share: %v", err)
		}
		cfgOrig, err := os.ReadFile(inRunCfg)
		if err != nil {
			t.Fatal(err)
		}
		sharedOrig, err := os.ReadFile(inRunShared)
		if err != nil {
			t.Fatal(err)
		}
		smbRef := body(ref)
		smbRef.Runtimes[2].ModelsDirs = []string{e.s, uncRun}
		d := body(smbRef)
		d.Models = []DocModel{
			{ID: "c", Runtime: "s", Path: uncCfg},
			{ID: "sh", Runtime: "s", Path: uncShared},
		}
		cWithPath := &Config{Path: hostCfg}
		if errs := CheckPanel(cWithPath, smbRef, d); errs != nil {
			t.Fatalf("CheckPanel errs %+v, want none (the run directory is checked by WithModels)", errs)
		}
		want := []FieldError{
			{"models[0].path", MsgHostDirFile},
			{"models[1].path", MsgHostDirFile},
		}
		if n, errs := cWithPath.WithModels(d); n != nil || !reflect.DeepEqual(errs, want) {
			t.Fatalf("WithModels n=%v errs %+v, want %+v", n, errs, want)
		}
		if got, err := os.ReadFile(inRunCfg); err != nil || string(got) != string(cfgOrig) {
			t.Fatalf("config.json modified: err=%v", err)
		}
		if got, err := os.ReadFile(inRunShared); err != nil || string(got) != string(sharedOrig) {
			t.Fatalf("config.shared-settings.json modified: err=%v", err)
		}
	})
	t.Run("PV12", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			want []FieldError
		}{
			{[]string{"--max-context", "131072", "--kv", "int8", "--kv-resident", "on", "--prefill", "4096", "--spec", "mtp",
				"--spec-min-p", "0.5", "--vram-reserve-mib", "512", "--expert-cache", "auto"}, nil},
			{[]string{"--batch-size", "4"}, []FieldError{{"models[0].args[0]", msgPanelStrataArg}}},
			{[]string{"--kv", "a/b"}, []FieldError{{"models[0].args[0]", "flag --kv needs exactly one value matching ^[A-Za-z0-9._-]{1,32}$"}}},
			{[]string{"--kv"}, []FieldError{{"models[0].args[0]", "flag --kv needs exactly one value matching ^[A-Za-z0-9._-]{1,32}$"}}},
			{[]string{"--kv", "int8", "int4"}, []FieldError{{"models[0].args[2]", msgPanelStrataArg}}},
			{[]string{"--kv=int8"}, []FieldError{{"models[0].args[0]", msgPanelStrataArg}}},
			{[]string{"--kv", strings.Repeat("a", 33)}, []FieldError{{"models[0].args[0]", "flag --kv needs exactly one value matching ^[A-Za-z0-9._-]{1,32}$"}}},
			// Q12: начало новой группы (--…) не засчитывается значением предыдущего флага.
			{[]string{"--kv", "--layer-split"}, []FieldError{{"models[0].args[0]", "flag --kv needs exactly one value matching ^[A-Za-z0-9._-]{1,32}$"},
				{"models[0].args[1]", msgPanelStrataArg}}},
			{[]string{"--max-context", "8192", "--kv", "--peer-device", "1"}, []FieldError{
				{"models[0].args[2]", "flag --kv needs exactly one value matching ^[A-Za-z0-9._-]{1,32}$"}, {"models[0].args[3]", msgPanelStrataArg}}},
		} {
			d := body(ref)
			d.Models = []DocModel{{ID: "m", Runtime: "s", Path: e.rc, Args: tc.args}}
			if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, tc.want) {
				t.Errorf("%q: errs %+v", tc.args, errs)
			}
			d.Models[0].Args = nil
			d.Models[0].Profiles = []DocProfile{{Name: "p", Args: tc.args}}
			var want []FieldError
			for _, fe := range tc.want {
				want = append(want, FieldError{strings.Replace(fe.Field, "models[0].args", "models[0].profiles[0].args", 1), fe.Message})
			}
			if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
				t.Errorf("profile %q: errs %+v", tc.args, errs)
			}
		}
	})
	t.Run("hand file with engine flags", func(t *testing.T) {
		dir := testEnv(t)
		fakeStrataDir(t, filepath.Join(dir, "s"))
		runConfig(t, filepath.Join(dir, "s", "m.json"), []string{"--max-context", "8192"}, true)
		head := "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: '%LOCALLM_TEST_DIR%\\s'\nmodels:\n  q:\n    runtime: s\n    path: '%LOCALLM_TEST_DIR%\\s\\m.json'\n    args: "
		c, err := loadWith(t, "", head+"['--foo', 'bar', '--kv', 'int8', '--max-context', '65536']\n")
		if err != nil {
			t.Fatal(err)
		}
		if m := c.Models[0]; m.ContextLength != 65536 || !m.Vision || !m.RT.Available || ReadsGGUF(m) || c.ModelWarnings != nil {
			t.Fatalf("model %+v warnings %v", m, c.ModelWarnings)
		}
		c, err = loadWith(t, "", head+"['--kv', 'int8']\n")
		if err != nil || !reflect.DeepEqual(c.ModelWarnings, map[string][]string{"q": {"context_not_pinned"}}) || c.Models[0].ContextLength != 8192 {
			t.Fatalf("not pinned: %v %+v", err, c)
		}
		if _, err := loadWith(t, "", head+"['--batch', '4']\n"); err == nil || !strings.Contains(err.Error(), "models.q.args: --batch: parallelism is set by locallm-host") {
			t.Fatalf("parallel flag: %v", err)
		}
	})
}

// K8 §15.2, PV10: папка рантайма и папки моделей из панели — сетевой диск, несуществующая папка, % в пути, UNC;
// default_args — запретный список, %VAR%, управляющие символы.
func TestK8RuntimeFolderRules(t *testing.T) {
	e := newPanelEnv(t)
	ref := e.refDoc()
	add := func(r DocRuntime) *ModelsDoc {
		d := body(ref)
		d.Runtimes = append(d.Runtimes, r)
		return d
	}
	for _, tc := range []struct {
		name string
		rt   DocRuntime
		want []FieldError
	}{
		{"ok", DocRuntime{ID: "n", Kind: "llama", Dir: e.l1 + `\`, ModelsDirs: []string{e.r1}, DefaultArgs: &[]string{"-ngl", "50"}}, nil},
		{"missing folder", DocRuntime{ID: "n", Kind: "llama", Dir: e.base + `\nope`}, []FieldError{{"runtimes.n.dir", msgPanelFolder}}},
		{"file, not a folder", DocRuntime{ID: "n", Kind: "llama", Dir: e.p}, []FieldError{{"runtimes.n.dir", msgPanelFolder}}},
		{"percent", DocRuntime{ID: "n", Kind: "llama", Dir: `%LOCALAPPDATA%\llama`}, []FieldError{{"runtimes.n.dir", msgPanelEnv}}},
		{"relative", DocRuntime{ID: "n", Kind: "llama", Dir: `llama`}, []FieldError{{"runtimes.n.dir", msgPanelPlain}}},
		{"prefix", DocRuntime{ID: "n", Kind: "llama", Dir: `\\?\` + e.l1}, []FieldError{{"runtimes.n.dir", msgPanelPlain}}},
		{"UNC", DocRuntime{ID: "n", Kind: "llama", Dir: `\\srv\share\llama`}, []FieldError{{"runtimes.n.dir", msgPanelUNC}}},
		{"control", DocRuntime{ID: "n", Kind: "llama", Dir: e.l1 + "\t"}, []FieldError{{"runtimes.n.dir", msgPanelControl}}},
		{"models_dirs missing", DocRuntime{ID: "n", Kind: "llama", Dir: e.l1, ModelsDirs: []string{e.r1, e.base + `\nope`}},
			[]FieldError{{"runtimes.n.models_dirs[1]", msgPanelFolder}}},
		{"models_dirs percent", DocRuntime{ID: "n", Kind: "strata", Dir: e.s, ModelsDirs: []string{`%TEMP%`}},
			[]FieldError{{"runtimes.n.models_dirs[0]", msgPanelEnv}}},
		{"default_args", DocRuntime{ID: "n", Kind: "llama", Dir: e.l1, DefaultArgs: &[]string{"--log-file", "%X%", "a\nb"}},
			[]FieldError{{"runtimes.n.default_args[0]", "flag --log-file cannot be set from the panel; edit models.yaml by hand"},
				{"runtimes.n.default_args[1]", msgPanelEnv}, {"runtimes.n.default_args[2]", msgPanelControl}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if errs := CheckPanel(e.c, ref, add(tc.rt)); !reflect.DeepEqual(errs, tc.want) {
				t.Fatalf("errs %+v", errs)
			}
		})
	}
	t.Run("network drive", func(t *testing.T) {
		old := driveType
		var asked []string
		driveType = func(v string) uint32 { asked = append(asked, v); return windows.DRIVE_REMOTE }
		defer func() { driveType = old }()
		errs := CheckPanel(e.c, ref, add(DocRuntime{ID: "n", Kind: "llama", Dir: e.l1, ModelsDirs: []string{e.r1}}))
		if !reflect.DeepEqual(errs, []FieldError{{"runtimes.n.dir", msgPanelNetwork}, {"runtimes.n.models_dirs[0]", msgPanelNetwork}}) ||
			!reflect.DeepEqual(asked, []string{filepath.VolumeName(e.l1), filepath.VolumeName(e.r1)}) {
			t.Fatalf("errs %+v asked %q", errs, asked)
		}
		// Неизменённые папки опорного документа PV10 не проверяет (PV8).
		asked = nil
		if errs := CheckPanel(e.c, ref, body(ref)); errs != nil || asked != nil {
			t.Fatalf("unchanged: %+v asked %q", errs, asked)
		}
	})
}

// K9 §15.2: PV1 и PV3 — по корням рантайма модели.
func TestK9RootsPerRuntime(t *testing.T) {
	e := newPanelEnv(t)
	ref := e.refDoc()
	d := body(ref)
	d.Models = []DocModel{
		{ID: "a", Runtime: "l1", Path: e.a1, Args: []string{"--mmproj", e.mm2}},
		{ID: "b", Runtime: "l2", Path: e.a2, Args: []string{"--lora", e.b2 + "," + e.b1}},
		{ID: "c", Runtime: "l2", Path: e.a1, Profiles: []DocProfile{{Name: "p", Args: []string{"--mmproj", e.a1}}}},
	}
	want := []FieldError{
		{"models[1].args[1]", "--lora: " + msgPanelOutside},
		{"models[2].path", msgPanelOutside},
		{"models[2].profiles[0].args[1]", "--mmproj: " + msgPanelOutside},
	}
	if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("errs %+v", errs)
	}
	// Метки hand_only — по тем же корням.
	marks := HandOnlyMarks(e.c, d)
	if marks[0].Path || marks[0].Args || !marks[1].Args || marks[1].Path || !marks[2].Path || !marks[2].Profiles[0] {
		t.Fatalf("marks %+v", marks)
	}
}

// K12 §15.2: кодирование → разбор → тот же каталог; версия 1 → 2 не теряет модели и не меняет argv.
func TestK12EncodeRoundTrip(t *testing.T) {
	dir := testEnv(t)
	c, err := loadFileMode(t, profilesYAML, "models_dirs: ['%LOCALLM_TEST_DIR%']\n")
	if err != nil {
		t.Fatal(err)
	}
	data := EncodeModels(c.ModelsDoc)
	n, errs := c.WithModelsFile(data, true)
	if errs != nil {
		t.Fatal(errs)
	}
	if !reflect.DeepEqual(n.ModelIDs(), c.ModelIDs()) {
		t.Fatalf("ids %v", n.ModelIDs())
	}
	for i := range c.Models {
		a, b := c.Models[i], n.Models[i]
		if !reflect.DeepEqual(c.Argv(a), n.Argv(b)) || a.ContextLength != b.ContextLength || !a.SameLaunch(b) {
			t.Fatalf("%s: argv %q / %q", a.ID, c.Argv(a), n.Argv(b))
		}
	}
	if r, _ := n.Runtime("llama"); r.Implicit || !reflect.DeepEqual(r.ModelsDirs, []string{canon(t, dir)}) {
		t.Fatalf("runtime %+v", r)
	}
	// Второй круг: документ версии 2 кодируется в тот же текст.
	if again := EncodeModels(n.ModelsDoc); string(again) != string(data) {
		t.Fatalf("second encode differs:\n%s\n%s", data, again)
	}
	if parsed, errs := ParseModels(data); errs != nil || !reflect.DeepEqual(parsed, n.ModelsDoc) {
		t.Fatalf("parsed %+v errs %v", parsed, errs)
	}
}

// K13 §15.2: у каждого имени запуска своя копия RT; SameLaunch учитывает запускные поля RT.
func TestK13SameLaunchRT(t *testing.T) {
	testEnv(t)
	c, err := loadFileMode(t, profilesYAML, "")
	if err != nil {
		t.Fatal(err)
	}
	c.Models[0].RT.DefaultArgs[0] = "changed"
	for _, m := range c.Models[1:] {
		if m.RT.DefaultArgs[0] != "-c" {
			t.Fatalf("%s shares RT.DefaultArgs", m.ID)
		}
	}
	if c.Runtimes[0].DefaultArgs[0] != "-c" || c.Llama.DefaultArgs[0] != "-c" {
		t.Fatal("runtime shares DefaultArgs with a launch name")
	}
	base := Model{Path: "p", Args: []string{"a"}, RT: RuntimeSpec{ID: "l", Kind: "llama", Dir: `C:\l`, Exe: "x.exe", Argv0: `C:\l\x.exe`,
		DefaultArgs: []string{"-ngl", "99"}, Available: true}}
	same := []func(*Model){
		func(m *Model) { m.RT.ID = "other" },
		func(m *Model) { m.RT.Available = false },
		func(m *Model) { m.RT.Problem = "gone" },
		func(m *Model) { m.ContextLength = 5; m.Vision = true },
	}
	differ := []func(*Model){
		func(m *Model) { m.RT.Kind = "strata" },
		func(m *Model) { m.RT.Dir = `C:\l2` },
		func(m *Model) { m.RT.Exe = "y.exe" },
		func(m *Model) { m.RT.Argv0 = `C:\l\.\x.exe` },
		func(m *Model) { m.RT.DefaultArgs = []string{"-ngl", "98"} },
		func(m *Model) { m.RT.DefaultArgs = nil },
	}
	for i, f := range same {
		o := base
		o.RT.DefaultArgs = slices.Clone(base.RT.DefaultArgs)
		f(&o)
		if !base.SameLaunch(o) {
			t.Errorf("same %d: %+v", i, o.RT)
		}
	}
	for i, f := range differ {
		o := base
		o.RT.DefaultArgs = slices.Clone(base.RT.DefaultArgs)
		f(&o)
		if base.SameLaunch(o) {
			t.Errorf("differ %d: %+v", i, o.RT)
		}
	}
}

// K14 §15.2: ошибки рантаймов и моделей Strata не содержат значений аргументов, путей и содержимого файлов.
func TestK14ErrorsHaveNoValues(t *testing.T) {
	dir := testEnv(t)
	const secret = "SENTINEL-rt-Qx81"
	t.Setenv("LOCALLM_TEST_TOKEN", secret)
	fakeStrataDir(t, filepath.Join(dir, "s"))
	bad := filepath.Join(dir, "s", "bad.json")
	if err := os.WriteFile(bad, []byte(`{"exe": 1, "args": ["`+secret+`"], "tokenizer": "`+secret+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	notJSON := filepath.Join(dir, "s", "nj.json")
	if err := os.WriteFile(notJSON, []byte(secret+"{"), 0o644); err != nil {
		t.Fatal(err)
	}
	good := runConfig(t, filepath.Join(dir, "s", "g.json"), []string{"--max-context", "8192"}, false)
	for _, doc := range []*ModelsDoc{
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: secret}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: dir, Exe: secret + `\x.exe`}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: dir, ModelsDirs: []string{secret}}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: dir, ModelsDirs: []string{dir + `\model.gguf`, "%LOCALLM_TEST_TOKEN%"}}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: dir, DefaultArgs: &[]string{"--api-key", "%LOCALLM_TEST_TOKEN%", "-m", secret}}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "a", Kind: "llama", Dir: "%LOCALLM_TEST_TOKEN%"}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: bad}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: notJSON}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: dir + `\s\` + secret + ".json"}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: good, Args: []string{secret}, Profiles: []DocProfile{{Name: "p", Args: []string{"--kv " + secret}}}}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: good, Args: []string{"--max-context", secret}}}},
		// Q5: имя флага после раскрытия %VAR% — секрет, флаг и значение одним элементом.
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: good, Args: []string{"--%LOCALLM_TEST_TOKEN% 1"}}}},
		{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
			Models: []DocModel{{ID: "m", Runtime: "s", Path: good, Profiles: []DocProfile{{Name: "p", Args: []string{"--kv", "x", "--%LOCALLM_TEST_TOKEN%=1"}}}}}},
	} {
		_, errs := (&Config{}).WithModels(doc)
		if errs == nil {
			t.Fatalf("%+v: want errors", doc)
		}
		if text := fmt.Sprint(errs); strings.Contains(text, secret) {
			t.Fatalf("value leaked: %s", text)
		}
	}
	// Панель: PV10 и PV12 тоже без значений.
	errs := CheckPanel(&Config{}, nil, &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{
		{ID: "a", Kind: "llama", Dir: `C:\` + secret, ModelsDirs: []string{`D:\` + secret}, DefaultArgs: &[]string{secret}},
		{ID: "s", Kind: "strata", Dir: dir + `\s`}},
		Models: []DocModel{{ID: "m", Runtime: "s", Path: good, Args: []string{"--kv", secret + "/x", secret}}}})
	if errs == nil || strings.Contains(fmt.Sprint(errs), secret) {
		t.Fatalf("panel: %+v", errs)
	}
}

// K15 §15.2: исключение PV8 в контексте рантайма и поля (§5.6 v3), подтесты (а)–(з).
func TestK15PV8Context(t *testing.T) {
	e := newPanelEnv(t)
	handArgs := []string{"--log-file", "x"}
	p2 := touch(t, filepath.Join(e.out, "z.gguf")) // ручной путь моделей x (l2) и y (l1)
	pv2 := FieldError{"", "flag --log-file cannot be set from the panel; edit models.yaml by hand"}
	at := func(fe FieldError, field string) FieldError { fe.Field = field; return fe }
	ref := e.refDoc(
		DocModel{ID: "m", Runtime: "l1", Path: e.p, Args: handArgs},
		DocModel{ID: "n", Runtime: "l1", Path: e.a1},
		DocModel{ID: "k", Runtime: "l1", Path: e.b1, Args: []string{"--mmproj", e.mm2, "--lora", e.a2 + "," + e.b1}},
		DocModel{ID: "x", Runtime: "l2", Path: p2, Args: handArgs},
		DocModel{ID: "y", Runtime: "l1", Path: p2, Args: handArgs},
	)
	check := func(t *testing.T, d *ModelsDoc, want []FieldError) {
		t.Helper()
		if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
			t.Fatalf("errs %+v\nwant %+v", errs, want)
		}
	}
	t.Run("a unchanged", func(t *testing.T) { check(t, body(ref), nil) })
	t.Run("b rebound to another llama runtime", func(t *testing.T) {
		d := body(ref)
		d.Models[0].Runtime = "l2"
		check(t, d, []FieldError{{"models[0].path", msgPanelOutside}, at(pv2, "models[0].args[0]")})
	})
	t.Run("c rebound to strata", func(t *testing.T) {
		d := body(ref)
		d.Models[0].Runtime = "s"
		check(t, d, []FieldError{{"models[0].path", msgPanelOutside}, {"models[0].args[0]", msgPanelStrataArg}})
	})
	t.Run("d root removed", func(t *testing.T) {
		d := body(ref)
		d.Runtimes[0].ModelsDirs = []string{e.r2}
		check(t, d, []FieldError{{"models[1].path", msgPanelOutside}, {"models[2].path", msgPanelOutside}, {"models[2].args[3]", "--lora: " + msgPanelOutside}})
	})
	t.Run("e same hand path at a new model of another runtime", func(t *testing.T) {
		d := body(ref)
		d.Models = append(d.Models, DocModel{ID: "new", Runtime: "l2", Path: e.p})
		check(t, d, []FieldError{{"models[5].path", msgPanelOutside}})
	})
	t.Run("f only default_args change", func(t *testing.T) {
		d := body(ref)
		d.Runtimes[0].DefaultArgs = &[]string{"-ngl", "50"}
		check(t, d, nil)
	})
	t.Run("g file args inside a removed root", func(t *testing.T) {
		d := body(ref)
		d.Runtimes[0].ModelsDirs = []string{e.r1}
		check(t, d, []FieldError{{"models[2].args[1]", "--mmproj: " + msgPanelOutside}, {"models[2].args[3]", "--lora: " + msgPanelOutside}})
	})
	t.Run("h rebound model does not borrow values of the target runtime", func(t *testing.T) {
		d := body(ref)
		d.Models[4].Runtime = "l2"
		d.Models = append(d.Models, DocModel{ID: "z", Runtime: "l2", Path: p2, Args: handArgs})
		check(t, d, []FieldError{{"models[4].path", msgPanelOutside}, at(pv2, "models[4].args[0]")})
	})
	t.Run("kind changed", func(t *testing.T) {
		d := body(ref)
		d.Runtimes[1] = DocRuntime{ID: "l2", Kind: "strata", Dir: e.s}
		check(t, d, []FieldError{{"models[3].path", msgPanelOutside}, {"models[3].args[0]", msgPanelStrataArg}})
	})
}

// K16 §15.2, §5.5 п. 20: флаги параллельности и многокарточного режима в args модели и профиля Strata — ошибка в любом
// источнике.
func TestK16ParallelFlags(t *testing.T) {
	dir := testEnv(t)
	fakeStrataDir(t, filepath.Join(dir, "s"))
	good := runConfig(t, filepath.Join(dir, "s", "g.json"), []string{"--max-context", "8192"}, false)
	for _, tc := range []struct{ flag, want string }{
		{"--batch", "--batch: parallelism is set by locallm-host"},
		{"--slots", "--slots: parallelism is set by locallm-host"},
		{"--batch-groups", "--batch-groups: parallelism is set by locallm-host"},
		{"--parallel", "--parallel: parallelism is set by locallm-host"},
		{"--peer-device", "--peer-device: locallm-host runs one GPU"},
		{"--expert-cache-device1", "--expert-cache-device1: locallm-host runs one GPU"},
		{"--expert-cache-device2", "--expert-cache-device2: locallm-host runs one GPU"},
		{"--expert-cache-device3", "--expert-cache-device3: locallm-host runs one GPU"},
		{"--layer-split", "--layer-split: locallm-host runs one GPU"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			head := "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: '%LOCALLM_TEST_DIR%\\s'\nmodels:\n  q:\n    runtime: s\n    path: " + q(good) + "\n"
			if _, err := loadWith(t, "", head+"    args: ['"+tc.flag+"', '2']\n"); err == nil || !strings.Contains(err.Error(), "models.q.args: "+tc.want) {
				t.Fatalf("model args: %v", err)
			}
			if _, err := loadWith(t, "", head+"    profiles:\n      p: ['"+tc.flag+"', '2']\n"); err == nil || !strings.Contains(err.Error(), "models.q.profiles.p: "+tc.want) {
				t.Fatalf("profile args: %v", err)
			}
			doc := &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir + `\s`}},
				Models: []DocModel{{ID: "q", Runtime: "s", Path: good, Profiles: []DocProfile{{Name: "p", Args: []string{tc.flag, "2"}}}}}}
			if _, errs := (&Config{}).WithModels(doc); !reflect.DeepEqual(errs, []FieldError{{"models[0].profiles[0].args", tc.want}}) {
				t.Fatalf("API: %+v", errs)
			}
		})
	}
}

// K17 §15.2, AC37: UNC-путь llama.server_exe (часть загрузки и записи) и UNC-исключение §5.2 только для llama из файла.
func TestK17UNCServerExe(t *testing.T) {
	dir := testEnv(t)
	if !runtimeDirSyntax(`\\srv\share\llama`, true) || runtimeDirSyntax(`\\srv\share\llama`, false) ||
		runtimeDirSyntax(`\\?\C:\llama`, true) || runtimeDirSyntax(`C:\llama:ads`, true) || !runtimeDirSyntax(`C:\llama`, false) {
		t.Fatal("UNC rule")
	}
	if s := LlamaRuntimeSpec(`\\srv\share\llama\llama-server.exe`, []string{"-ngl", "1"}); s.Dir != `\\srv\share\llama` ||
		s.Argv0 != `\\srv\share\llama\llama-server.exe` || s.Exe != "llama-server.exe" || s.Kind != "llama" || s.ID != "llama" || !s.Available {
		t.Fatalf("spec %+v", s)
	}
	t.Run("end to end through C$", func(t *testing.T) {
		unc := `\\localhost\` + strings.Replace(dir, ":", "$", 1)
		if _, err := os.Stat(unc + `\llama-server.exe`); err != nil {
			t.Skip("no access to the administrative share: ", err)
		}
		exe := unc + `\llama-server.exe`
		c, err := loadWith(t, "llama:\n  server_exe: "+q(exe)+"\n", "version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n")
		if err != nil {
			t.Fatal(err)
		}
		if m := c.Models[0]; m.RT.Dir != filepath.Clean(unc) || c.Argv(m)[0] != exe {
			t.Fatalf("RT %+v", m.RT)
		}
		// Q9: сохранение из панели шагами PutModels — 5a, PV9, правила панели, сборка каталога, запись.
		doc := c.ModelsDoc.clone()
		doc.Implicit, doc.Version = nil, 0
		if errs := CompleteV2Form(c.ModelsDoc, doc); errs != nil || !SameRuntimes(c.ModelsDoc, doc) {
			t.Fatalf("5a: %+v", errs)
		}
		if errs := CheckPanel(c, c.ModelsDoc, doc); errs != nil {
			t.Fatalf("panel rules: %+v", errs)
		}
		saved, ferrs := c.WithModels(doc)
		if ferrs != nil {
			t.Fatalf("catalog: %+v", ferrs)
		}
		data := EncodeModels(saved.ModelsDoc)
		if !strings.Contains(string(data), "dir: "+q(unc)+"\n") {
			t.Fatalf("file:\n%s", data)
		}
		n, errs := c.WithModelsFile(data, true)
		if errs != nil || n.Argv(n.Models[0])[0] != exe {
			t.Fatalf("v2: %+v %+v", errs, n)
		}
	})
	t.Run("strata UNC from file", func(t *testing.T) {
		if _, err := loadWith(t, "", "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: '\\\\srv\\share\\s'\n"); err == nil ||
			!strings.Contains(err.Error(), "runtimes.s.dir: must be an absolute path to a folder on a local disk") {
			t.Fatalf("strata UNC: %v", err)
		}
	})
}

// K17 §15.2: из панели UNC-папка llama принимается только тем же значением, что в опорном документе.
func TestK17UNCPanelRule(t *testing.T) {
	ref := &ModelsDoc{Version: 1, Implicit: &DocRuntime{ID: "llama", Kind: "llama", Dir: `\\srv\share\llama`, Exe: "llama-server.exe", DefaultArgs: &[]string{}}}
	d := &ModelsDoc{}
	if errs := CompleteV2Form(ref, d); errs != nil {
		t.Fatal(errs)
	}
	if errs := CheckPanel(&Config{}, ref, d); errs != nil {
		t.Fatalf("same UNC: %+v", errs)
	}
	d.Runtimes[0].Dir = `\\srv\share\other`
	if errs := CheckPanel(&Config{}, ref, d); !reflect.DeepEqual(errs, []FieldError{{"runtimes.llama.dir", msgPanelUNC}}) {
		t.Fatalf("other UNC: %+v", errs)
	}
	// Тот же UNC у другого рантайма — не исключение.
	d.Runtimes[0].Dir = `\\srv\share\llama`
	d.Runtimes = append(d.Runtimes, DocRuntime{ID: "b", Kind: "llama", Dir: `\\srv\share\llama`})
	if errs := CheckPanel(&Config{}, ref, d); !reflect.DeepEqual(errs, []FieldError{{"runtimes.b.dir", msgPanelUNC}}) {
		t.Fatalf("UNC of another runtime: %+v", errs)
	}
}

// PV9: каноническая запись раздела runtimes.
func TestSameRuntimes(t *testing.T) {
	e := newPanelEnv(t)
	junction(t, filepath.Join(e.base, "l1j"), e.l1)
	ref := e.refDoc()
	def := slices.Clone(defaultArgs)
	for _, tc := range []struct {
		name   string
		change func(d *ModelsDoc)
		same   bool
	}{
		{"identical", func(d *ModelsDoc) {}, true},
		{"case", func(d *ModelsDoc) { d.Runtimes[0].Dir = strings.ToUpper(e.l1) }, true},
		{"trailing separator and dot", func(d *ModelsDoc) { d.Runtimes[0].Dir = e.l1 + `\.\` }, true},
		{"junction", func(d *ModelsDoc) { d.Runtimes[0].Dir = filepath.Join(e.base, "l1j") }, true},
		{"default exe written", func(d *ModelsDoc) { d.Runtimes[0].Exe = "LLAMA-SERVER.EXE" }, true},
		{"default args written", func(d *ModelsDoc) { d.Runtimes[0].DefaultArgs = &def }, true},
		{"strata default models_dirs written", func(d *ModelsDoc) { d.Runtimes[2].ModelsDirs = []string{e.s} }, true},
		{"models_dirs case", func(d *ModelsDoc) { d.Runtimes[1].ModelsDirs = []string{strings.ToLower(e.r2)} }, true},
		{"order", func(d *ModelsDoc) { d.Runtimes[0], d.Runtimes[1] = d.Runtimes[1], d.Runtimes[0] }, false},
		{"added", func(d *ModelsDoc) { d.Runtimes = append(d.Runtimes, DocRuntime{ID: "n", Kind: "llama", Dir: e.l1}) }, false},
		{"removed", func(d *ModelsDoc) { d.Runtimes = d.Runtimes[:2] }, false},
		{"empty", func(d *ModelsDoc) { d.Runtimes = nil }, false},
		{"renamed", func(d *ModelsDoc) { d.Runtimes[0].ID = "L1" }, false},
		{"kind", func(d *ModelsDoc) { d.Runtimes[1].Kind = "strata" }, false},
		{"dir", func(d *ModelsDoc) { d.Runtimes[0].Dir = e.l2 }, false},
		{"exe", func(d *ModelsDoc) { d.Runtimes[0].Exe = "x.exe" }, false},
		{"models_dirs", func(d *ModelsDoc) { d.Runtimes[0].ModelsDirs = []string{e.r1} }, false},
		{"models_dirs order", func(d *ModelsDoc) { d.Runtimes[0].ModelsDirs = []string{e.r2, e.r1} }, false},
		{"default_args", func(d *ModelsDoc) { d.Runtimes[0].DefaultArgs = &[]string{} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := body(ref)
			tc.change(d)
			if got := SameRuntimes(ref, d); got != tc.same {
				t.Fatalf("SameRuntimes = %v", got)
			}
		})
	}
	// Неявный рантайм версии 1 — как рантайм llama; признак неявного не сравнивается.
	im := &DocRuntime{ID: "llama", Kind: "llama", Dir: e.l1, Exe: "llama-server.exe", ModelsDirs: []string{e.r1}, DefaultArgs: &def}
	v1 := &ModelsDoc{Version: 1, Implicit: im}
	if !SameRuntimes(v1, &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "llama", Kind: "llama", Dir: e.l1, ModelsDirs: []string{e.r1}}}}) {
		t.Fatal("implicit runtime differs from the same llama runtime")
	}
	if SameRuntimes(v1, &ModelsDoc{RuntimesSet: true}) || !SameRuntimes(&ModelsDoc{Version: 1}, &ModelsDoc{RuntimesSet: true}) {
		t.Fatal("empty sections")
	}
}

// Шаг 5a (§10.3, ПР5, ПР6): форма v2 тела PUT по опорному документу.
func TestCompleteV2Form(t *testing.T) {
	im := &DocRuntime{ID: "llama", Kind: "llama", Dir: `C:\llama`, Exe: "llama-server.exe", DefaultArgs: &[]string{}}
	t.Run("version 1 with implicit runtime", func(t *testing.T) {
		ref := &ModelsDoc{Version: 1, Implicit: im, Models: []DocModel{{ID: "a", Path: "x"}}}
		d := &ModelsDoc{Models: []DocModel{{ID: "a", Path: "x"}, {ID: "b", Path: "y"}}}
		if errs := CompleteV2Form(ref, d); errs != nil {
			t.Fatal(errs)
		}
		want := &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{*im}, Models: []DocModel{{ID: "a", Runtime: "llama", Path: "x"}, {ID: "b", Runtime: "llama", Path: "y"}}}
		if !reflect.DeepEqual(d, want) {
			t.Fatalf("doc %+v", d)
		}
		d.Runtimes[0].DefaultArgs = &[]string{"changed"}
		if len(*im.DefaultArgs) != 0 {
			t.Fatal("runtime section is shared with the reference document")
		}
	})
	t.Run("version 1 without implicit runtime", func(t *testing.T) {
		d := &ModelsDoc{Models: []DocModel{{ID: "a", Path: "x"}}}
		if errs := CompleteV2Form(&ModelsDoc{Version: 1}, d); !reflect.DeepEqual(errs, []FieldError{{"models[0].runtime", "runtime is required"}}) {
			t.Fatalf("errs %+v", errs)
		}
		if d.Runtimes != nil || !d.RuntimesSet {
			t.Fatalf("doc %+v", d)
		}
	})
	t.Run("version 2", func(t *testing.T) {
		ref := &ModelsDoc{Version: 2, Runtimes: []DocRuntime{{ID: "l", Kind: "llama", Dir: `C:\l`}, {ID: "s", Kind: "strata", Dir: `C:\s`}},
			Models: []DocModel{{ID: "a", Runtime: "s", Path: "x"}}}
		d := &ModelsDoc{Models: []DocModel{{ID: "a", Path: "x"}, {ID: "b", Path: "y"}, {ID: "c", Runtime: "l", Path: "z"}}}
		errs := CompleteV2Form(ref, d)
		if !reflect.DeepEqual(errs, []FieldError{{"models[1].runtime", "runtime is required"}}) {
			t.Fatalf("errs %+v", errs)
		}
		if d.Models[0].Runtime != "s" || d.Models[2].Runtime != "l" || !reflect.DeepEqual(d.Runtimes, ref.Runtimes) {
			t.Fatalf("doc %+v", d)
		}
	})
	t.Run("explicit runtimes kept", func(t *testing.T) {
		ref := &ModelsDoc{Version: 1, Implicit: im}
		d := &ModelsDoc{RuntimesSet: true, Models: []DocModel{{ID: "a", Path: "x"}}}
		if errs := CompleteV2Form(ref, d); errs != nil || d.Runtimes != nil || d.Models[0].Runtime != "llama" {
			t.Fatalf("errs %+v doc %+v", errs, d)
		}
	})
}
