package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/control"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// adminStackFor — стенд newAdminStack над уже подготовленным каталогом h (конфиг читается после правок теста).
func adminStackFor(t *testing.T, h testutil.HostDir, mk backendFunc) *adminStack {
	t.Helper()
	cfg, err := config.Load(h.Config)
	if err != nil {
		t.Fatal(err)
	}
	b, logs := mk(cfg)
	a := &adminStack{h: h, clock: &fakeClock{t: time.Now()}}
	setup := func(s *server) {
		forget, _ := logs.(control.LogForgetter)
		a.cache = gguf.NewCache(0)
		a.ctl = control.New(control.Options{Live: s.live, Sched: s.sched, Logs: forget, Cache: a.cache,
			Scanner: gguf.NewScanner(a.cache, gguf.Limits{}, nil), Log: s.log})
		a.auth = control.NewAuth([][]byte{[]byte(testAdminKey)}, s.log)
		WithAdmin(a.ctl, a.auth)(s)
		WithHeaders(a.cache)(s)
		s.now = a.clock.Now
	}
	a.stack = newStack(t, cfg, b, logs, setup)
	return a
}

// getModelsAs — GET /api/admin/models с Bearer bearer: тело и ETag.
func (a *adminStack) getModelsAs(bearer string) (map[string]any, string) {
	a.t.Helper()
	resp, raw := a.admin(http.MethodGet, "/api/admin/models", "", bearer)
	return wantJSON(a.t, resp, raw, http.StatusOK), resp.Header.Get("ETag")
}

// runtimeView — элемент runtimes ответа GET /api/admin/models по id; nil — нет.
func runtimeView(v map[string]any, id string) map[string]any {
	rts, _ := v["runtimes"].([]any)
	for _, r := range rts {
		if rr, _ := r.(map[string]any); rr["id"] == id {
			return rr
		}
	}
	return nil
}

// modelView — элемент models ответа GET /api/admin/models по id; nil — нет.
func modelView(v map[string]any, id string) map[string]any {
	ms, _ := v["models"].([]any)
	for _, m := range ms {
		if mm, _ := m.(map[string]any); mm["id"] == id {
			return mm
		}
	}
	return nil
}

// canon — канонический путь (как config.Canonical) или провал теста.
func canon(t *testing.T, p string) string {
	t.Helper()
	c, err := config.Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// strataHost — models.yaml версии 2: рантайм llama (папки моделей — каталог моделей) с моделью a; поддельная Strata
// <Dir>\Strata-Q4 с run-конфигом install\strata-x.json и файлом списка russian\ban.json (2 пары) — рантайм s с моделью
// f и вариантом ru; рантайм gone без папки.
func strataHost(t *testing.T) testutil.HostDir {
	t.Helper()
	h := testutil.NewHostDir(t, testutil.HostOptions{Stubs: []string{"a.gguf", "b.gguf"}})
	sd := filepath.Join(h.Dir, "Strata-Q4")
	testutil.FakeStrata(t, sd)
	testutil.RunConfig(t, filepath.Join(sd, "install", "strata-x.json"), []string{"--kv", "int8"}, false)
	if err := os.MkdirAll(filepath.Join(sd, "russian"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "russian", "ban.json"), []byte("[[1, false], [2, -5]]"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.WriteModelsText(t, "version: 2\nruntimes:\n  llama:\n    kind: llama\n    dir: '"+llamaFolder(t)+"'\n    models_dirs: ['{models}']\n"+
		"  s:\n    kind: strata\n    dir: '{dir}\\Strata-Q4'\n  gone:\n    kind: llama\n    dir: '{dir}\\gone'\n"+
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n"+
		"  f:\n    runtime: s\n    path: '{dir}\\Strata-Q4\\install\\strata-x.json'\n    args: ['--max-context', '8192']\n"+
		"    variants:\n      ru: {logit_bias_file: '{dir}\\Strata-Q4\\russian\\ban.json'}\n")
	return h
}

// H19, AC24, AC43: GET /api/admin/models — version, local по виду сессии, рантаймы (неявный у версии 1) и поля модели.
func TestH19ModelsView(t *testing.T) {
	t.Run("version 1 shows the implicit runtime", func(t *testing.T) {
		a := newAdminStack(t, adminHostOptions(), fakeBackend(schedtest.New()))
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name, bearer string
			local        bool
		}{{"admin key", testAdminKey, false}, {"key session", a.login(), false}, {"tray code session", a.localLogin(), true}} {
			v, _ := a.getModelsAs(c.bearer)
			if v["local"] != c.local || v["version"] != float64(1) {
				t.Fatalf("%s: local %v, version %v", c.name, v["local"], v["version"])
			}
		}
		v, _ := a.getModelsAs(testAdminKey)
		want := []any{map[string]any{"id": "llama", "kind": "llama", "dir": filepath.Dir(exe), "exe": filepath.Base(exe),
			"models_dirs": []any{a.h.ModelsDir}, "default_args": []any{}, "implicit": true, "available": true,
			"stale": false, "problem": "", "version": "", "models": []any{"a", "b"}}}
		if !reflect.DeepEqual(v["runtimes"], want) {
			t.Fatalf("runtimes %v\nwant %v", v["runtimes"], want)
		}
		for _, id := range []string{"a", "b"} {
			if m := modelView(v, id); m["runtime"] != "llama" || m["kind"] != "llama" {
				t.Fatalf("model %v", m)
			}
		}
		if v["models_dirs"] == nil || v["default_args"] == nil || v["builtin_default_args"] == nil {
			t.Fatalf("top-level models_dirs %v, default_args %v, builtin_default_args %v", v["models_dirs"], v["default_args"], v["builtin_default_args"])
		}
		wantBuiltin := make([]any, 0, len(config.BuiltinDefaultArgs()))
		for _, a := range config.BuiltinDefaultArgs() {
			wantBuiltin = append(wantBuiltin, a)
		}
		if !reflect.DeepEqual(v["builtin_default_args"], wantBuiltin) {
			t.Fatalf("builtin_default_args=%v, want %v", v["builtin_default_args"], wantBuiltin)
		}
	})
	t.Run("empty version 1 without server_exe gets only the new runtime", func(t *testing.T) {
		a := newAdminStack(t, testutil.HostOptions{NoServerExe: true, ModelsText: "version: 1\n", Stubs: []string{"a.gguf"}},
			fakeBackend(schedtest.New()))
		v, etag := a.getModelsAs(testAdminKey)
		if !reflect.DeepEqual(v["runtimes"], []any{}) || v["version"] != float64(1) {
			t.Fatalf("before: runtimes %v, version %v", v["runtimes"], v["version"])
		}
		dir := llamaFolder(t)
		rts := []config.DocRuntime{{ID: "n", Kind: "llama", Dir: dir, ModelsDirs: []string{a.h.ModelsDir}}}
		resp, raw := a.putAs(a.localLogin(), etag, bodyJSON(t, rts, config.DocModel{ID: "m", Runtime: "n",
			Path: filepath.Join(a.h.ModelsDir, "a.gguf"), Args: []string{}, Profiles: []config.DocProfile{}}))
		wantJSON(t, resp, raw, http.StatusOK)
		v, _ = a.getModelsAs(testAdminKey)
		want := []any{map[string]any{"id": "n", "kind": "llama", "dir": dir, "exe": "", "models_dirs": []any{a.h.ModelsDir},
			"default_args": nil, "implicit": false, "available": true, "stale": false, "problem": "", "version": "",
			"models": []any{"m"}}}
		if v["version"] != float64(2) || !reflect.DeepEqual(v["runtimes"], want) {
			t.Fatalf("after: version %v, runtimes %v\nwant %v", v["version"], v["runtimes"], want)
		}
	})
	// Q14: в models.yaml у существующего варианта сменились файл списка или рантайм модели — до «Применить файл»
	// число записей неизвестно (nil), ни число, ни problem прежней записи новой строке не приписываются.
	t.Run("edited variant before reload", func(t *testing.T) {
		h := strataHost(t)
		a := adminStackFor(t, h, fakeBackend(schedtest.New()))
		sd := filepath.Join(h.Dir, "Strata-Q4")
		soft := filepath.Join(sd, "russian", "soft.json")
		if err := os.WriteFile(soft, []byte("[[3, 1]]"), 0o644); err != nil {
			t.Fatal(err)
		}
		edit := func(old, new string) {
			t.Helper()
			data, err := os.ReadFile(h.ModelsFile)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Replace(string(data), old, new, 1)
			if text == string(data) {
				t.Fatalf("%q not found in models.yaml", old)
			}
			if err := os.WriteFile(h.ModelsFile, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		variant := func(what, file string, entries any) {
			t.Helper()
			v, _ := a.getModelsAs(testAdminKey)
			if errs, _ := v["disk_errors"].([]any); len(errs) != 0 {
				t.Fatalf("%s: disk errors %v", what, errs)
			}
			got, _ := modelView(v, "f")["variants"].([]any)
			if len(got) != 1 {
				t.Fatalf("%s: variants %v", what, got)
			}
			g := got[0].(map[string]any)
			if g["logit_bias_file"] != file || g["entries"] != entries || g["problem"] != "" {
				t.Fatalf("%s: variant %v, want file %s entries %v", what, g, file, entries)
			}
		}
		edit(`russian\ban.json`, `russian\soft.json`)
		variant("file changed, before reload", soft, nil)
		a.adminJSON(http.MethodPost, "/api/admin/models/reload", `{}`, http.StatusOK)
		variant("file changed, after reload", soft, float64(1))
		// рантайм модели сменён вручную: применённая запись относится к прежнему рантайму
		edit("  f:\n    runtime: s\n", "  f:\n    runtime: s2\n")
		sb := testutil.FakeStrata(t, filepath.Join(h.Dir, "Strata-B")) // у двух рантаймов одной папки быть не может
		edit("  gone:\n", "  s2:\n    kind: strata\n    dir: '"+sb+"'\n    models_dirs: ['"+sd+"']\n  gone:\n")
		variant("runtime changed, before reload", soft, nil)
	})
	// Q20: в папке с учётом регистра ban.json и BAN.json — разные файлы: замена одного другим в models.yaml до
	// «Применить файл» не показывает число записей прежнего.
	t.Run("case sensitive folder", func(t *testing.T) {
		h := strataHost(t)
		// учёт регистра включается только у пустой папки (fsutil при отказе возвращает код 0): проверка — по файлам
		cs := filepath.Join(h.Dir, "Strata-Q4", "cs")
		if err := os.MkdirAll(cs, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = exec.Command("fsutil.exe", "file", "setCaseSensitiveInfo", cs, "enable").Run()
		lower, upper := filepath.Join(cs, "ban.json"), filepath.Join(cs, "BAN.json")
		if err := os.WriteFile(lower, []byte("[[1, false], [2, -5]]"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(upper, []byte("[[3, 1]]"), 0o644); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(lower); string(b) != "[[1, false], [2, -5]]" {
			t.Skip("case sensitive folders are unavailable here")
		}
		setList := func(from, to string) {
			t.Helper()
			data, err := os.ReadFile(h.ModelsFile)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Replace(string(data), from, to, 1)
			if text == string(data) {
				t.Fatalf("%q not found in models.yaml", from)
			}
			if err := os.WriteFile(h.ModelsFile, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		setList(`russian\ban.json`, `cs\ban.json`)
		a := adminStackFor(t, h, fakeBackend(schedtest.New()))
		if v, _ := a.getModelsAs(testAdminKey); modelView(v, "f")["variants"].([]any)[0].(map[string]any)["entries"] != float64(2) {
			t.Fatalf("applied ban.json: %v", modelView(v, "f")["variants"])
		}
		setList(`cs\ban.json`, `cs\BAN.json`)
		v, _ := a.getModelsAs(testAdminKey)
		g := modelView(v, "f")["variants"].([]any)[0].(map[string]any)
		if g["logit_bias_file"] != upper || g["entries"] != nil {
			t.Fatalf("before reload: %v", g)
		}
		a.adminJSON(http.MethodPost, "/api/admin/models/reload", `{}`, http.StatusOK)
		v, _ = a.getModelsAs(testAdminKey)
		if g = modelView(v, "f")["variants"].([]any)[0].(map[string]any); g["entries"] != float64(1) {
			t.Fatalf("after reload: %v", g)
		}
	})
	t.Run("strata runtime variants and stale availability", func(t *testing.T) {
		h := strataHost(t)
		a := adminStackFor(t, h, fakeBackend(schedtest.New()))
		sd := filepath.Join(h.Dir, "Strata-Q4")
		ban := filepath.Join(sd, "russian", "ban.json")
		v, _ := a.getModelsAs(a.localLogin())
		if v["local"] != true || v["version"] != float64(2) {
			t.Fatalf("local %v, version %v", v["local"], v["version"])
		}
		wantS := map[string]any{"id": "s", "kind": "strata", "dir": sd, "exe": "", "models_dirs": []any{sd},
			"default_args": nil, "implicit": false, "available": true, "stale": false, "problem": "", "version": "0.1.75.2",
			"models": []any{"f"}}
		if got := runtimeView(v, "s"); !reflect.DeepEqual(got, wantS) {
			t.Fatalf("runtime s %v\nwant %v", got, wantS)
		}
		if g := runtimeView(v, "gone"); g["available"] != false || g["stale"] != false || g["problem"] == "" || !reflect.DeepEqual(g["models"], []any{}) {
			t.Fatalf("runtime gone %v", g)
		}
		f := modelView(v, "f")
		wantInfo := map[string]any{"kind": "strata", "model_name": "m", "context": float64(8192), "vision": false}
		wantVar := []any{map[string]any{"name": "ru", "logit_bias_file": ban, "entries": float64(2), "hand_only": false, "problem": ""}}
		if f["runtime"] != "s" || f["kind"] != "strata" || !reflect.DeepEqual(f["info"], wantInfo) || !reflect.DeepEqual(f["variants"], wantVar) {
			t.Fatalf("model f %v", f)
		}
		ws, _ := f["warnings"].([]any)
		if len(ws) != 0 {
			t.Fatalf("warnings %v", ws)
		}
		// entries и problem варианта — из применённого каталога (Q6): до «Применить файл» они прежние, что бы ни
		// случилось с папкой и списком; available, stale и problem рантайма — на момент запроса.
		variant := func(what string, entries any, handOnly bool, problem string) {
			t.Helper()
			v, _ := a.getModelsAs(testAdminKey)
			want := []any{map[string]any{"name": "ru", "logit_bias_file": ban, "entries": entries, "hand_only": handOnly,
				"problem": problem}}
			if got := modelView(v, "f")["variants"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: variants %v, want %v", what, got, want)
			}
		}
		reload := func() {
			t.Helper()
			a.adminJSON(http.MethodPost, "/api/admin/models/reload", `{}`, http.StatusOK)
		}
		notApplied := `runtime "s" was not available when the models were applied`
		// Папка пропала после сборки каталога.
		moved := sd + "-moved"
		if err := os.Rename(sd, moved); err != nil {
			t.Fatal(err)
		}
		v, _ = a.getModelsAs(testAdminKey)
		s := runtimeView(v, "s")
		if s["available"] != false || s["stale"] != true || s["problem"] == "" || s["version"] != "" {
			t.Fatalf("runtime s after the folder is gone %v", s)
		}
		if f = modelView(v, "f"); f["info"] != nil {
			t.Fatalf("model f after the folder is gone %v", f)
		}
		// корней у недоступного рантайма нет: файл списка — вне папок моделей (hand_only по текущему диску)
		variant("folder gone, before reload", float64(2), true, "")
		reload()
		variant("folder gone, after reload", nil, true, notApplied)
		// Папка вернулась: до «Применить файл» каталог списка не содержит.
		if err := os.Rename(moved, sd); err != nil {
			t.Fatal(err)
		}
		if s := runtimeView(func() map[string]any { v, _ := a.getModelsAs(testAdminKey); return v }(), "s"); s["available"] != true || s["stale"] != true {
			t.Fatalf("runtime s after the folder is back %v", s)
		}
		variant("folder back, before reload", nil, false, notApplied)
		reload()
		variant("folder back, after reload", float64(2), false, "")
		// Список заменён (1 пара), models.yaml прежний: до «Применить файл» — прежнее число, после — новое.
		if err := os.WriteFile(ban, []byte("[[7, 3]]"), 0o644); err != nil {
			t.Fatal(err)
		}
		variant("list replaced, before reload", float64(2), false, "")
		reload()
		variant("list replaced, after reload", float64(1), false, "")
	})
}

// H21, AC24: сессия по ключу меняет флаг модели (runtimes не передан) — 200; первое сохранение — версия 2.
func TestH21KeySessionEditsModel(t *testing.T) {
	a := newAdminStack(t, adminHostOptions(), fakeBackend(schedtest.New()))
	token := a.login()
	v, etag := a.getModelsAs(token)
	if v["local"] != false {
		t.Fatalf("local %v", v["local"])
	}
	resp, raw := a.putAs(token, etag, docJSON(t, a.model("a", "a.gguf", "-c", "2048"), a.model("b", "b.gguf", "-c", "4096")))
	wantJSON(t, resp, raw, http.StatusOK)
	d := parsedFile(t, a.h.ModelsFile)
	if d.Version != 2 || len(d.Runtimes) != 1 || d.Runtimes[0].ID != "llama" || d.Models[0].Runtime != "llama" ||
		!reflect.DeepEqual(d.Models[0].Args, []string{"-c", "2048"}) {
		t.Fatalf("file %+v", d)
	}
	v, etag = a.getModelsAs(token)
	if m := modelView(v, "a"); !reflect.DeepEqual(m["args"], []any{"-c", "2048"}) {
		t.Fatalf("model a %v", m)
	}
	resp, raw = a.putAs(token, etag, docJSON(t, a.model("a", "a.gguf", "-c", "1024"), a.model("b", "b.gguf", "-c", "4096")))
	wantJSON(t, resp, raw, http.StatusOK)
	if d := parsedFile(t, a.h.ModelsFile); d.Version != 2 || !reflect.DeepEqual(d.Models[0].Args, []string{"-c", "1024"}) {
		t.Fatalf("second save %+v", d)
	}
}

// H22, AC29: удаление рантайма без моделей — 200, его нет в файле и в GET; с моделями — 422 с полем модели.
func TestH22DeleteRuntime(t *testing.T) {
	a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
	token := a.localLogin()
	d := parsedFile(t, a.h.ModelsFile)
	models := []config.DocModel{a.model("a", "a.gguf"), a.model("b", "b.gguf")}
	models[0].Runtime, models[1].Runtime = "llama", "llama"
	etag, before := a.etag(), readText(t, a.h.ModelsFile)
	resp, raw := a.putAs(token, etag, bodyJSON(t, []config.DocRuntime{d.Runtimes[1]}, models...))
	e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "config_invalid", "invalid_request_error")
	want := []any{map[string]any{"field": "models[0].runtime", "message": "runtime is not defined in runtimes"},
		map[string]any{"field": "models[1].runtime", "message": "runtime is not defined in runtimes"}}
	if !reflect.DeepEqual(e["details"], want) {
		t.Fatalf("details %v", e["details"])
	}
	if readText(t, a.h.ModelsFile) != before || a.etag() != etag {
		t.Fatal("models.yaml changed")
	}
	resp, raw = a.putAs(token, etag, bodyJSON(t, []config.DocRuntime{d.Runtimes[0]}, models...))
	wantJSON(t, resp, raw, http.StatusOK)
	after := parsedFile(t, a.h.ModelsFile)
	if len(after.Runtimes) != 1 || after.Runtimes[0].ID != "llama" {
		t.Fatalf("file runtimes %+v", after.Runtimes)
	}
	v, _ := a.getModelsAs(token)
	if runtimeView(v, "b") != nil || runtimeView(v, "llama") == nil || len(v["runtimes"].([]any)) != 1 {
		t.Fatalf("view runtimes %v", v["runtimes"])
	}
}

// H23: probe — llama, Strata, не рантайм (422 runtime_not_recognized), папки нет (422 config_invalid), сессия не с
// ПК (403).
func TestH23Probe(t *testing.T) {
	a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
	token := a.localLogin()
	probe := func(bearer, dir string) (*http.Response, []byte) {
		body, _ := json.Marshal(map[string]string{"dir": dir})
		return a.admin(http.MethodPost, "/api/admin/runtimes/probe", string(body), bearer)
	}
	lf := llamaFolder(t)
	resp, raw := probe(token, lf)
	want := map[string]any{"kind": "llama", "dir": canon(t, lf), "version": "", "available": true, "problem": "",
		"suggested_id": "llama-2", "models_dirs": []any{}, "found": float64(0), "already": ""}
	if got := wantJSON(t, resp, raw, http.StatusOK); !reflect.DeepEqual(got, want) {
		t.Fatalf("llama %v\nwant %v", got, want)
	}
	// Папка рантайма llama документа: already — его имя.
	l1 := parsedFile(t, a.h.ModelsFile).Runtimes[0].Dir
	resp, raw = probe(token, l1)
	if got := wantJSON(t, resp, raw, http.StatusOK); got["already"] != "llama" || got["kind"] != "llama" {
		t.Fatalf("known folder %v", got)
	}
	sd := filepath.Join(t.TempDir(), "Strata-Q4")
	testutil.FakeStrata(t, sd)
	testutil.RunConfig(t, filepath.Join(sd, "install", "strata-x.json"), []string{"--kv", "int8"}, false)
	testutil.RunConfig(t, filepath.Join(sd, "install", "other.json"), []string{"--kv", "int8"}, false)
	resp, raw = probe(token, sd)
	want = map[string]any{"kind": "strata", "dir": canon(t, sd), "version": "0.1.75.2", "available": true, "problem": "",
		"suggested_id": "strata-q4", "models_dirs": []any{canon(t, sd)}, "found": float64(1), "already": ""}
	if got := wantJSON(t, resp, raw, http.StatusOK); !reflect.DeepEqual(got, want) {
		t.Fatalf("strata %v\nwant %v", got, want)
	}
	resp, raw = probe(token, t.TempDir())
	if e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "runtime_not_recognized", "invalid_request_error"); e["message"] != "the folder is not a llama.cpp or Strata runtime" {
		t.Fatalf("not a runtime %v", e)
	}
	resp, raw = probe(token, filepath.Join(t.TempDir(), "missing"))
	e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "config_invalid", "invalid_request_error")
	if !reflect.DeepEqual(e["details"], []any{map[string]any{"field": "dir", "message": "folder does not exist"}}) {
		t.Fatalf("missing folder %v", e)
	}
	for _, bearer := range []string{testAdminKey, a.login()} {
		resp, raw = probe(bearer, sd)
		if e := wantError(t, resp, raw, http.StatusForbidden, "local_session_required", "permission_error"); strings.Contains(string(raw), "Strata") {
			t.Fatalf("403 reveals the folder: %v", e)
		}
	}
}

// scanGroup — группа runtimes ответа scan по id; nil — нет.
func scanGroup(v map[string]any, id string) map[string]any {
	gs, _ := v["runtimes"].([]any)
	for _, g := range gs {
		if gg, _ := g.(map[string]any); gg["id"] == id {
			return gg
		}
	}
	return nil
}

// field — значения поля key элементов списка list.
func field(list any, key string) []any {
	out := []any{}
	items, _ := list.([]any)
	for _, it := range items {
		out = append(out, it.(map[string]any)[key])
	}
	return out
}

// H24: scan с параметром runtime и без него; группы по рантаймам; недоступный рантайм — в errors.
func TestH24ScanRuntime(t *testing.T) {
	h := strataHost(t)
	a := adminStackFor(t, h, fakeBackend(schedtest.New()))
	sd := filepath.Join(h.Dir, "Strata-Q4")
	aPath, bPath := filepath.Join(h.ModelsDir, "a.gguf"), filepath.Join(h.ModelsDir, "b.gguf")
	cfgPath := filepath.Join(sd, "install", "strata-x.json")
	goneMsg := regexp.MustCompile(`^runtime "gone" is not available: `)

	v, _ := a.adminJSON(http.MethodGet, "/api/admin/scan?runtime=llama", "", http.StatusOK)
	if !reflect.DeepEqual(field(v["files"], "path"), []any{aPath, bPath}) || !reflect.DeepEqual(v["roots"], []any{h.ModelsDir}) ||
		!reflect.DeepEqual(field(v["files"], "used_by"), []any{[]any{"a"}, []any{}}) {
		t.Fatalf("llama: %v", v)
	}
	g := scanGroup(v, "llama")
	if len(v["runtimes"].([]any)) != 1 || g["kind"] != "llama" || !reflect.DeepEqual(g["roots"], []any{h.ModelsDir}) ||
		!reflect.DeepEqual(field(g["files"], "path"), []any{aPath, bPath}) ||
		!reflect.DeepEqual(g["configs"], []any{}) || !reflect.DeepEqual(g["errors"], []any{}) || g["truncated"] != false {
		t.Fatalf("llama group %v", g)
	}

	v, _ = a.adminJSON(http.MethodGet, "/api/admin/scan?runtime=s", "", http.StatusOK)
	g = scanGroup(v, "s")
	wantCfg := []any{map[string]any{"path": cfgPath, "model_name": "m", "shape_title": "", "context_length": float64(0),
		"vision": false, "used_by": []any{"f"}, "warning": "", "error": ""}}
	if len(v["runtimes"].([]any)) != 1 || g["kind"] != "strata" || !reflect.DeepEqual(g["roots"], []any{sd}) ||
		!reflect.DeepEqual(g["configs"], wantCfg) ||
		!reflect.DeepEqual(g["files"], []any{}) || !reflect.DeepEqual(v["files"], []any{}) || !reflect.DeepEqual(v["roots"], []any{sd}) {
		t.Fatalf("strata: %v", v)
	}

	v, _ = a.adminJSON(http.MethodGet, "/api/admin/scan", "", http.StatusOK)
	if !reflect.DeepEqual(field(v["runtimes"], "id"), []any{"llama", "s", "gone"}) ||
		!reflect.DeepEqual(field(v["files"], "path"), []any{aPath, bPath}) || !reflect.DeepEqual(v["roots"], []any{h.ModelsDir, sd}) {
		t.Fatalf("all: %v", v)
	}
	if g := scanGroup(v, "llama"); !reflect.DeepEqual(g["roots"], []any{h.ModelsDir}) {
		t.Fatalf("all, llama roots %v", g["roots"])
	}
	if g := scanGroup(v, "s"); !reflect.DeepEqual(g["configs"], wantCfg) || !reflect.DeepEqual(g["roots"], []any{sd}) {
		t.Fatalf("all, strata group %v", g)
	}
	msgs := field(v["errors"], "message")
	if len(msgs) != 1 || !goneMsg.MatchString(msgs[0].(string)) {
		t.Fatalf("all, errors %v", v["errors"])
	}
	if g := scanGroup(v, "gone"); len(g["errors"].([]any)) != 1 || !reflect.DeepEqual(g["files"], []any{}) || !reflect.DeepEqual(g["roots"], []any{}) {
		t.Fatalf("gone group %v", g)
	}

	v, _ = a.adminJSON(http.MethodGet, "/api/admin/scan?runtime=gone", "", http.StatusOK)
	if msgs := field(v["errors"], "message"); len(msgs) != 1 || !goneMsg.MatchString(msgs[0].(string)) || !reflect.DeepEqual(v["files"], []any{}) {
		t.Fatalf("gone: %v", v)
	}
	resp, raw := a.admin(http.MethodGet, "/api/admin/scan?runtime=zz", "", testAdminKey)
	if e := wantError(t, resp, raw, http.StatusNotFound, "not_found", "invalid_request_error"); e["message"] != `runtime "zz" is not defined` {
		t.Fatalf("unknown runtime %v", e)
	}
}

// wantPct — ожидаемая запись ПР10: каждый байт UTF-8 вне A-Za-z0-9-._~ — %XX заглавными цифрами.
func wantPct(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ПР10: путь журнала движка — заголовок X-Locallm-Engine-Log только у имени запуска Strata и только в
// GET /api/admin/logs; значение — %XX-запись пути, обратимая байт в байт.
func TestAdminLogsEngineLogPath(t *testing.T) {
	h := strataHost(t)
	logDir := filepath.Join(h.Dir, "Журналы и логи")
	data, err := os.ReadFile(h.Config)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "dir: '"+filepath.Join(h.Dir, "logs")+"'", "dir: '"+logDir+"'", 1)
	if text == string(data) {
		t.Fatal("logging.dir not found in locallm.yaml")
	}
	if err := os.WriteFile(h.Config, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	a := adminStackFor(t, h, fakeBackend(schedtest.New()))
	path := logDir + `\strata-m-66.engine.log` // имя запуска f: hex("f") = 66
	resp, body := a.admin(http.MethodGet, "/api/admin/logs?model=f", "", testAdminKey)
	got := resp.Header.Get("X-Locallm-Engine-Log")
	if resp.StatusCode != http.StatusOK || got != wantPct(path) {
		t.Fatalf("strata: %d %q %s\nwant %q", resp.StatusCode, got, body, wantPct(path))
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._~%-]+$`).MatchString(got) || !strings.Contains(got, "%D0%96") {
		t.Fatalf("header %q", got)
	}
	if dec, err := url.PathUnescape(got); err != nil || dec != path {
		t.Fatalf("decoded %q %v, want %q", dec, err, path)
	}
	resp, _ = a.admin(http.MethodGet, "/api/admin/logs?model=a", "", testAdminKey)
	if _, ok := resp.Header["X-Locallm-Engine-Log"]; resp.StatusCode != http.StatusOK || ok {
		t.Fatalf("llama: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = a.call(http.MethodGet, "/api/logs?model=f", "", testKey)
	if _, ok := resp.Header["X-Locallm-Engine-Log"]; resp.StatusCode != http.StatusOK || ok {
		t.Fatalf("client /api/logs: %d %v", resp.StatusCode, resp.Header)
	}
	// Q8: загруженная f перепривязана к llama без перезапуска — хвост принадлежит процессу Strata, заголовок — по виду
	// работающего поколения, а не по новому каталогу.
	if r, raw := a.call(http.MethodPost, "/api/swap", `{"model":"f"}`, testKey); r.StatusCode != http.StatusOK {
		t.Fatalf("swap f: %d %s", r.StatusCode, raw)
	}
	_, etag := a.getModelsAs(testAdminKey)
	a2, f2 := a.model("a", "a.gguf"), a.model("f", "a.gguf")
	a2.Runtime, f2.Runtime = "llama", "llama"
	r, raw := a.putAs(testAdminKey, etag, docJSON(t, a2, f2))
	if v := wantJSON(t, r, raw, http.StatusOK); !reflect.DeepEqual(v["restart_required"], []any{"f"}) {
		t.Fatalf("PUT %s", raw)
	}
	for _, q := range []string{"?model=f", ""} {
		resp, _ = a.admin(http.MethodGet, "/api/admin/logs"+q, "", testAdminKey)
		if got := resp.Header.Get("X-Locallm-Engine-Log"); resp.StatusCode != http.StatusOK || got != wantPct(path) {
			t.Fatalf("logs%s after rebinding the running f: %d %q", q, resp.StatusCode, got)
		}
	}
	// Q17: f выгружена — без ?model= отдаётся хвост последней запускавшейся f (процесс Strata), и заголовок есть:
	// имя и вид — от источника журнала вместе с хвостом.
	if r, raw := a.call(http.MethodPost, "/api/unload", "", testKey); r.StatusCode != http.StatusAccepted {
		t.Fatalf("unload: %d %s", r.StatusCode, raw)
	}
	schedtest.Eventually(t, 10*time.Second, func() bool {
		snap := a.sched.Snapshot()
		return snap.Current == "" && snap.Phase == scheduler.PhaseEmpty
	})
	resp, body = a.admin(http.MethodGet, "/api/admin/logs", "", testAdminKey)
	if got := resp.Header.Get("X-Locallm-Engine-Log"); resp.StatusCode != http.StatusOK || got != wantPct(path) ||
		!strings.Contains(string(body), "--- start pid=") {
		t.Fatalf("logs after unloading f: %d %q\n%s", resp.StatusCode, got, body)
	}
}

// Q23, R24: llama.server_exe задан через %VAR% (весь путь или имя файла). Удалённая сессия ни в одном поле ответа (dir,
// exe, problem, ошибки поиска) не видит раскрытых значений — ни у неявного рантайма версии 1, ни у рантайма llama после
// перехода на версию 2 (переход делает удалённая сессия или сессия с ПК), в том числе когда программа пропала из папки.
// Удалённый PUT документа версии 1 принимается (200): запись рантайма с раскрытыми значениями хост пишет сам; маска в
// теле удалённого PUT не принимается за значение.
func TestImplicitRuntimeSourceHiddenFromRemote(t *testing.T) {
	const prog = "q23-secret-server.exe"
	for _, c := range []struct {
		name, wantExe string
		whole         bool
		secrets       []string
	}{
		{"whole path", `%LOCALLM_Q23_EXE%`, true, []string{"q23-secret-folder", "q23-secret-server"}},
		{"file name", `%LOCALLM_Q23_NAME%`, false, []string{"q23-secret-server"}},
	} {
		for _, by := range []string{"remote", "local"} {
			t.Run(c.name+"/migrated by "+by, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "q23-secret-folder")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				exe := filepath.Join(dir, prog)
				writeProg := func() {
					if err := os.WriteFile(exe, []byte("x"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				writeProg()
				t.Setenv("LOCALLM_Q23_EXE", exe)
				t.Setenv("LOCALLM_Q23_NAME", prog)
				o := adminHostOptions()
				wantDir := ""
				o.ServerExe = c.wantExe
				if !c.whole {
					wantDir = dir
					o.ServerExe = dir + `\` + c.wantExe
				}
				a := newAdminStack(t, o, fakeBackend(schedtest.New()))
				key := a.login()
				local := a.localLogin()
				noSecrets := func(what string, raw []byte) {
					t.Helper()
					for _, s := range c.secrets {
						if strings.Contains(strings.ToLower(string(raw)), s) {
							t.Fatalf("%s reveals %q:\n%s", what, s, raw)
						}
					}
				}
				// remote — проверки удалённых сессий (ключ администратора и сессия по ключу); problem "" — программа есть.
				remote := func(stage string, implicit bool, problem string) map[string]any {
					t.Helper()
					var last map[string]any
					for _, bearer := range []string{testAdminKey, key} {
						resp, raw := a.admin(http.MethodGet, "/api/admin/models", "", bearer)
						v := wantJSON(t, resp, raw, http.StatusOK)
						noSecrets(stage+": remote GET /api/admin/models", raw)
						r := runtimeView(v, "llama")
						if r["dir"] != wantDir || r["exe"] != c.wantExe || r["implicit"] != implicit ||
							r["available"] != (problem == "") || r["problem"] != problem {
							t.Fatalf("%s: remote view of runtime llama: %v", stage, r)
						}
						for _, q := range []string{"/api/admin/scan?runtime=llama", "/api/admin/scan"} {
							resp, raw := a.admin(http.MethodGet, q, "", bearer)
							sv := wantJSON(t, resp, raw, http.StatusOK)
							noSecrets(stage+": remote GET "+q, raw)
							if problem != "" {
								want := fmt.Sprintf("runtime %q is not available: %s", "llama", problem)
								if errs, _ := sv["errors"].([]any); len(errs) != 1 || errs[0].(map[string]any)["message"] != want {
									t.Fatalf("%s: %s errors %v, want %q", stage, q, sv["errors"], want)
								}
							}
						}
						last = v
					}
					return last
				}
				missing := c.wantExe + " not found in the runtime folder"
				remote("version 1", true, "")
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
				remote("version 1, program gone", true, missing)
				writeProg()

				// Переход на версию 2.
				who := local
				if by == "remote" {
					who = key
				}
				_, etag := a.getModelsAs(who)
				body := docJSON(t, a.model("a", "a.gguf"), a.model("b", "b.gguf"))
				resp, raw := a.putAs(who, etag, body)
				wantJSON(t, resp, raw, http.StatusOK)
				noSecrets("PUT response", raw)
				// Запись рантайма в файле — раскрытые значения (§5.4): её видит сессия с ПК.
				lv, _ := a.getModelsAs(local)
				if lr := runtimeView(lv, "llama"); lv["version"] != float64(2) || !strings.EqualFold(lr["dir"].(string), dir) ||
					lr["exe"] != prog || lr["implicit"] != false {
					t.Fatalf("local view after the migration: version %v, runtime %v", lv["version"], lr)
				}
				file, err := os.ReadFile(a.h.ModelsFile)
				if err != nil || !strings.Contains(string(file), prog) {
					t.Fatalf("models.yaml after the migration (%v):\n%s", err, file)
				}
				rv := remote("version 2", false, "")

				// Удалённый PUT возвращает рантайм как показан (маска): это не новое значение и не смена рантайма.
				r := runtimeView(rv, "llama")
				doc := map[string]any{"runtimes": []any{map[string]any{"id": "llama", "kind": "llama", "dir": r["dir"],
					"exe": r["exe"], "models_dirs": r["models_dirs"], "default_args": r["default_args"]}},
					"models": []any{map[string]any{"id": "a", "runtime": "llama", "path": filepath.Join(a.h.ModelsDir, "a.gguf")}}}
				data, _ := json.Marshal(doc)
				_, etag = a.getModelsAs(key)
				resp, raw = a.putAs(key, etag, string(data))
				wantJSON(t, resp, raw, http.StatusOK)
				noSecrets("remote PUT with the masked runtime", raw)
				if after, _ := os.ReadFile(a.h.ModelsFile); !strings.Contains(string(after), prog) {
					t.Fatalf("the mask was written to models.yaml:\n%s", after)
				}
				lv, _ = a.getModelsAs(local)
				if lr := runtimeView(lv, "llama"); !strings.EqualFold(lr["dir"].(string), dir) || lr["exe"] != prog {
					t.Fatalf("local view after the remote PUT: %v", lr)
				}
				remote("version 2 after the remote PUT", false, "")
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
				remote("version 2, program gone", false, missing)
			})
		}
	}
}

// H23: browse с поддельным диалогом — путь, отмена ({"path": ""}), второй запрос при открытом диалоге — 409 dialog_open,
// сессия не с ПК (ключ как Bearer и сессия по ключу) — 403 local_session_required до открытия окна; обрыв запроса
// отменяет контекст диалога.
func TestH23Browse(t *testing.T) {
	type call struct {
		start string
		done  <-chan struct{}
	}
	calls := make(chan call, 8)
	reply := make(chan string, 8)
	var ctl *control.Controller
	withPicker := func(s *server) {
		ctl = control.New(control.Options{Live: s.live, Sched: s.sched, Log: s.log,
			PickFolder: func(ctx context.Context, start string) (string, error) {
				calls <- call{start, ctx.Done()}
				select {
				case p := <-reply:
					return p, nil
				case <-ctx.Done():
					return "", nil
				}
			}})
		WithAdmin(ctl, s.auth)(s)
	}
	a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()), withPicker)
	token := a.localLogin()
	browse := func(bearer, body string) (*http.Response, []byte) {
		return a.admin(http.MethodPost, "/api/admin/browse", body, bearer)
	}
	// Путь.
	reply <- `C:\Strata-Q4`
	resp, raw := browse(token, `{"start":"C:\\"}`)
	if got := wantJSON(t, resp, raw, http.StatusOK); !reflect.DeepEqual(got, map[string]any{"path": `C:\Strata-Q4`}) {
		t.Fatalf("picked %v", got)
	}
	if c := <-calls; c.start != `C:\` {
		t.Fatalf("start %q", c.start)
	}
	// Отмена — пустой путь; тело без start.
	reply <- ""
	resp, raw = browse(token, `{}`)
	if got := wantJSON(t, resp, raw, http.StatusOK); !reflect.DeepEqual(got, map[string]any{"path": ""}) {
		t.Fatalf("cancelled %v", got)
	}
	if c := <-calls; c.start != "" {
		t.Fatalf("start %q", c.start)
	}
	// Второй запрос при открытом диалоге — 409 dialog_open, диалог не открывается второй раз.
	first := make(chan []byte, 1)
	go func() {
		resp, raw := browse(token, `{}`)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("first: %d %s", resp.StatusCode, raw)
		}
		first <- raw
	}()
	<-calls
	resp, raw = browse(token, `{}`)
	if e := wantError(t, resp, raw, http.StatusConflict, "dialog_open", "conflict_error"); e["message"] != "a folder dialog is already open on the PC" {
		t.Fatalf("second %v", e)
	}
	select {
	case c := <-calls:
		t.Fatalf("second dialog opened: %+v", c)
	default:
	}
	reply <- `D:\Models`
	if got := <-first; !strings.Contains(string(got), `"path":"D:\\Models"`) {
		t.Fatalf("first %s", got)
	}
	// Сессия не с ПК — 403 до открытия окна.
	for _, bearer := range []string{testAdminKey, a.login()} {
		resp, raw = browse(bearer, `{"start":"C:\\"}`)
		wantError(t, resp, raw, http.StatusForbidden, "local_session_required", "permission_error")
	}
	select {
	case c := <-calls:
		t.Fatalf("dialog opened for a remote session: %+v", c)
	default:
	}
	// Неизвестное поле тела — 400, диалога нет.
	resp, raw = browse(token, `{"dir":"C:\\"}`)
	wantError(t, resp, raw, http.StatusBadRequest, "invalid_request", "invalid_request_error")
	// Обрыв запроса: контекст диалога отменяется, следующий запрос открывает диалог.
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url+"/api/admin/browse", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	gone := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		gone <- err
	}()
	c := <-calls
	cancel()
	<-gone
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("dialog context not cancelled after the client went away")
	}
	reply <- `E:\x`
	schedtest.Eventually(t, 5*time.Second, func() bool {
		resp, raw = browse(token, `{}`)
		return resp.StatusCode == http.StatusOK
	})
	if got := wantJSON(t, resp, raw, http.StatusOK); got["path"] != `E:\x` {
		t.Fatalf("after abort %v", got)
	}
}
