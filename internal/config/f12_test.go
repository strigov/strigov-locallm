//go:build windows

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// F12 (общее правило §6.2, I1): исходные файлы модели любого вида — run-конфиг Strata и файлы списков смещений
// вариантов llama и Strata — не могут лежать в каталоге run и в папке журналов (logging.dir): отказ правил PUT
// (WithModels), «Применить файл» (WithModelsFile) и загрузки конфига (Load); файлы целы.
func TestF12ConfigSourcesOutsideHostDirs(t *testing.T) {
	const msg = "file cannot be inside a host service directory"
	if MsgHostDirFile != msg {
		t.Fatalf("MsgHostDirFile = %q, want %q", MsgHostDirFile, msg)
	}
	e := newPanelEnv(t)
	hostCfg := filepath.Join(e.base, "locallm.yaml")
	modelsPath := filepath.Join(e.base, "models.yaml")
	logDir := filepath.Join(e.base, "logs")
	runDir := filepath.Join(e.base, "run")
	if err := os.WriteFile(hostCfg, []byte("models_file: "+q(modelsPath)+"\nlogging:\n  dir: "+q(logDir)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bias := []byte(`[[1,false]]`)
	write := func(p string, b []byte) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	biasRun := write(filepath.Join(runDir, "m-41", "config.json"), bias)
	biasLogs := write(filepath.Join(logDir, "strata-m-41.engine.log.1"), bias)
	rcLogs := runConfig(t, filepath.Join(logDir, "m.json"), []string{"--max-context", "8192"}, false)
	rcLogsBytes, err := os.ReadFile(rcLogs)
	if err != nil {
		t.Fatal(err)
	}

	head := "version: 2\nruntimes:\n  l1:\n    kind: llama\n    dir: " + q(e.l1) + "\n    models_dirs: [" + q(e.r1) + "]\n" +
		"  s:\n    kind: strata\n    dir: " + q(e.s) + "\n"
	if err := os.WriteFile(modelsPath, []byte(head+"models:\n  ok:\n    runtime: l1\n    path: "+q(e.a1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(hostCfg)
	if err != nil {
		t.Fatalf("Load valid: %v", err)
	}
	if loaded.Logging.Dir != logDir {
		t.Fatalf("logging.dir = %q, want %q", loaded.Logging.Dir, logDir)
	}

	t.Run("PUT", func(t *testing.T) {
		ref := &ModelsDoc{Version: 2, Runtimes: []DocRuntime{
			{ID: "l1", Kind: "llama", Dir: e.l1, ModelsDirs: []string{e.r1}},
			{ID: "s", Kind: "strata", Dir: e.s, ModelsDirs: []string{e.s, logDir}},
		}}
		d := body(ref)
		d.Models = []DocModel{
			{ID: "lr", Runtime: "l1", Path: e.a1, Variants: []DocVariant{{Name: "v", LogitBiasFile: biasRun}}},
			{ID: "ll", Runtime: "l1", Path: e.b1, Variants: []DocVariant{{Name: "v", LogitBiasFile: biasLogs}}},
			{ID: "sl", Runtime: "s", Path: rcLogs},
			{ID: "sb", Runtime: "s", Path: e.rc, Variants: []DocVariant{{Name: "v", LogitBiasFile: biasLogs}}},
		}
		want := []FieldError{
			{"models[0].variants[0].logit_bias_file", msg},
			{"models[1].variants[0].logit_bias_file", msg},
			{"models[2].path", msg},
			{"models[3].variants[0].logit_bias_file", msg},
		}
		if n, errs := loaded.WithModels(d); n != nil || !reflect.DeepEqual(errs, want) {
			t.Fatalf("WithModels n=%v errs %+v, want %+v", n, errs, want)
		}
	})

	t.Run("apply file and Load", func(t *testing.T) {
		for _, tc := range []struct {
			name, models, field string
		}{
			{"llama bias in run", "  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasRun) + "}\n",
				"models.a.variants.v.logit_bias_file"},
			{"llama bias in logs", "  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasLogs) + "}\n",
				"models.a.variants.v.logit_bias_file"},
			{"strata run config in logs", "  a:\n    runtime: s\n    path: " + q(rcLogs) + "\n", "models.a.path"},
			{"strata bias in logs", "  a:\n    runtime: s\n    path: " + q(e.rc) + "\n    variants:\n      v: {logit_bias_file: " + q(biasLogs) + "}\n",
				"models.a.variants.v.logit_bias_file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				text := head + "models:\n" + tc.models
				if n, errs := loaded.WithModelsFile([]byte(text), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{tc.field, msg}}) {
					t.Fatalf("WithModelsFile n=%v errs=%+v, want %s: %s", n, errs, tc.field, msg)
				}
				if err := os.WriteFile(modelsPath, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(hostCfg); err == nil || !strings.Contains(err.Error(), msg) {
					t.Fatalf("Load: %v, want %q", err, msg)
				}
			})
		}
	})

	// Q18: у недоступного рантайма (§5.5 п. 23) содержимое не читается, но местоположение исходника проверяется.
	rcRun := runConfig(t, filepath.Join(runDir, "m.json"), []string{"--max-context", "8192"}, false)
	rcRunBytes, err := os.ReadFile(rcRun)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("unavailable runtime", func(t *testing.T) {
		gone := "version: 2\nruntimes:\n  gl:\n    kind: llama\n    dir: " + q(filepath.Join(e.base, "gone-l")) + "\n" +
			"  gs:\n    kind: strata\n    dir: " + q(filepath.Join(e.base, "gone-s")) + "\n"
		for _, tc := range []struct {
			name, models, field string
		}{
			{"strata run config in run", "  a:\n    runtime: gs\n    path: " + q(rcRun) + "\n", "models.a.path"},
			{"strata run config in logs", "  a:\n    runtime: gs\n    path: " + q(rcLogs) + "\n", "models.a.path"},
			{"strata bias in run", "  a:\n    runtime: gs\n    path: " + q(e.rc) + "\n    variants:\n      v: {logit_bias_file: " + q(biasRun) + "}\n",
				"models.a.variants.v.logit_bias_file"},
			{"llama bias in logs", "  a:\n    runtime: gl\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasLogs) + "}\n",
				"models.a.variants.v.logit_bias_file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				text := gone + "models:\n" + tc.models
				if n, errs := loaded.WithModelsFile([]byte(text), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{tc.field, msg}}) {
					t.Fatalf("WithModelsFile n=%v errs=%+v, want %s: %s", n, errs, tc.field, msg)
				}
				if err := os.WriteFile(modelsPath, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(hostCfg); err == nil || !strings.Contains(err.Error(), msg) {
					t.Fatalf("Load: %v, want %q", err, msg)
				}
			})
		}
		// исходник вне служебных папок у недоступного рантайма по-прежнему принимается без чтения
		text := gone + "models:\n  a:\n    runtime: gs\n    path: " + q(filepath.Join(e.base, "nope.json")) + "\n"
		if err := os.WriteFile(modelsPath, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(hostCfg); err != nil {
			t.Fatalf("Load unavailable outside host dirs: %v", err)
		}
	})

	// Q17 (б), Q22, П1: исходник с несколькими именами, одно из которых — файл служебной папки (host.log, crash.log,
	// журнал движка в logging.dir; файл в run\<ключ>\), — отказ приёма каталога для поля исходника, исходник цел.
	biasOut := write(filepath.Join(e.base, "lists", "hl.json"), bias)
	t.Run("host file is a source", func(t *testing.T) {
		for _, tc := range []struct {
			name, at, src, models, field string
		}{
			{"llama bias as host.log", filepath.Join(logDir, "host.log"), biasOut,
				"  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasOut) + "}\n",
				"models.a.variants.v.logit_bias_file"},
			{"strata run config as crash.log", filepath.Join(logDir, "crash.log"), e.rc, "  a:\n    runtime: s\n    path: " + q(e.rc) + "\n",
				"models.a.path"},
			{"strata bias as engine log of a running model", filepath.Join(logDir, "strata-m-62.engine.log"), biasOut,
				"  a:\n    runtime: s\n    path: " + q(e.rc) + "\n    variants:\n      v: {logit_bias_file: " + q(biasOut) + "}\n",
				"models.a.variants.v.logit_bias_file"},
			{"strata run config as run file", filepath.Join(runDir, "m-62", "config.json"), e.rc, "  a:\n    runtime: s\n    path: " + q(e.rc) + "\n",
				"models.a.path"},
			{"llama bias as run file", filepath.Join(runDir, "m-62", "name.txt"), biasOut,
				"  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasOut) + "}\n",
				"models.a.variants.v.logit_bias_file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before, err := os.ReadFile(tc.src)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(tc.at), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(tc.src, tc.at); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(tc.at)
				text := head + "models:\n" + tc.models
				if n, errs := loaded.WithModelsFile([]byte(text), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{tc.field, msg}}) {
					t.Fatalf("WithModelsFile n=%v errs=%+v, want %s: %s", n, errs, tc.field, msg)
				}
				if err := os.WriteFile(modelsPath, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(hostCfg); err == nil || !strings.Contains(err.Error(), tc.field+": "+msg) {
					t.Fatalf("Load: %v, want %s: %q", err, tc.field, msg)
				}
				if after, err := os.ReadFile(tc.src); err != nil || string(after) != string(before) {
					t.Fatalf("source changed: %v", err)
				}
				if err := os.Remove(tc.at); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(hostCfg); err != nil {
					t.Fatalf("Load without the link: %v", err)
				}
			})
		}
		// Q22: символьная ссылка вне служебных папок, цель которой под другим именем — файл служебной папки
		// (host.log, журнал движка): число имён и идентичность берутся у цели — отказ, цель цела.
		for _, at := range []string{filepath.Join(logDir, "host.log"), filepath.Join(logDir, "strata-m-62.engine.log")} {
			t.Run("symlink source to "+filepath.Base(at), func(t *testing.T) {
				sym := filepath.Join(e.base, "lists", "sym.json")
				if err := os.Symlink(biasOut, sym); err != nil {
					t.Skipf("symlinks are not available: %v", err)
				}
				defer os.Remove(sym)
				if err := os.Link(biasOut, at); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(at)
				text := head + "models:\n  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(sym) + "}\n"
				field := "models.a.variants.v.logit_bias_file"
				if n, errs := loaded.WithModelsFile([]byte(text), true); n != nil || !reflect.DeepEqual(errs, []FieldError{{field, msg}}) {
					t.Fatalf("WithModelsFile n=%v errs=%+v, want %s: %s", n, errs, field, msg)
				}
				if got, err := os.ReadFile(biasOut); err != nil || string(got) != string(bias) {
					t.Fatalf("source changed: %v", err)
				}
			})
		}
		// ссылка вне служебных папок (не файл хоста) — исходник принимается
		other := filepath.Join(e.base, "other-name.json")
		if err := os.Link(biasOut, other); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(other)
		text := head + "models:\n  a:\n    runtime: l1\n    path: " + q(e.a1) + "\n    variants:\n      v: {logit_bias_file: " + q(biasOut) + "}\n"
		if n, errs := loaded.WithModelsFile([]byte(text), true); n == nil || len(errs) != 0 {
			t.Fatalf("link outside host dirs refused: %+v", errs)
		}
	})

	// Q18, П2: служебной папки ещё нет — вложенность проверяется по нормализованному каноническому пути.
	t.Run("missing host dir", func(t *testing.T) {
		missingLogs := filepath.Join(e.base, "no-logs-yet", "Logs")
		cfg2 := filepath.Join(e.base, "cfg2", "locallm.yaml")
		if err := os.MkdirAll(filepath.Dir(cfg2), 0o755); err != nil {
			t.Fatal(err)
		}
		models2 := filepath.Join(e.base, "cfg2", "models.yaml")
		if err := os.WriteFile(cfg2, []byte("models_file: "+q(models2)+"\nlogging:\n  dir: "+q(missingLogs)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gone := "version: 2\nruntimes:\n  gs:\n    kind: strata\n    dir: " + q(filepath.Join(e.base, "gone-s")) + "\n"
		upper := strings.ToUpper(filepath.Join(e.base, "no-logs-yet", "logs"))
		for _, tc := range []struct{ name, models, field string }{
			{"run config in missing logs", "  a:\n    runtime: gs\n    path: " + q(filepath.Join(upper, "m.json")) + "\n", "models.a.path"},
			{"run config in missing run", "  a:\n    runtime: gs\n    path: " + q(filepath.Join(e.base, "cfg2", "run", "x", "m.json")) + "\n", "models.a.path"},
			{"bias in missing logs", "  a:\n    runtime: gs\n    path: " + q(filepath.Join(e.base, "nope.json")) + "\n    variants:\n      v: {logit_bias_file: " +
				q(filepath.Join(missingLogs, "..", "Logs", "b.json")) + "}\n", "models.a.variants.v.logit_bias_file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := os.WriteFile(models2, []byte(gone+"models:\n"+tc.models), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(cfg2); err == nil || !strings.Contains(err.Error(), tc.field+": "+msg) {
					t.Fatalf("Load: %v, want %s: %q", err, tc.field, msg)
				}
			})
		}
		if !InsideHostDir(filepath.Join(upper, "a", "b.json"), []string{missingLogs}) || InsideHostDir(filepath.Join(e.base, "no-logs-yet", "Logs2", "b"), []string{missingLogs}) {
			t.Fatal("InsideHostDir with a missing dir")
		}
		if _, err := os.Stat(missingLogs); !os.IsNotExist(err) {
			t.Fatalf("host dir created: %v", err)
		}
	})

	for _, f := range []struct {
		p string
		b []byte
	}{{biasRun, bias}, {biasLogs, bias}, {rcLogs, rcLogsBytes}, {rcRun, rcRunBytes}, {biasOut, bias}} {
		if got, err := os.ReadFile(f.p); err != nil || string(got) != string(f.b) {
			t.Fatalf("%s changed: err=%v", f.p, err)
		}
	}
}
