package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// biasFile пишет файл списка смещений.
func biasFile(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("[[1, false], [2, -5]]"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// recordOpens подменяет config.OpenBiasFile: пути, которые хост открыл для чтения списков.
func recordOpens(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var opened []string
	prev := config.OpenBiasFile
	config.OpenBiasFile = func(p string) (io.ReadCloser, error) {
		mu.Lock()
		opened = append(opened, p)
		mu.Unlock()
		return prev(p)
	}
	t.Cleanup(func() { config.OpenBiasFile = prev })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(opened)
	}
}

// unchanged — файл моделей и ETag прежние, каталог не применялся.
func (a *adminStack) unchanged(before, etag string) {
	a.t.Helper()
	if readText(a.t, a.h.ModelsFile) != before || a.etag() != etag || strings.Contains(a.logs.String(), "models applied") {
		a.t.Fatal("models.yaml or catalog changed")
	}
}

// PV13 через HTTP: сессия по ключу, раздел runtimes не передан; файл варианта вне папок моделей — 422 с полем PV13, файл
// и ETag прежние; внутри папок — 200.
func TestPutVariantsKeySessionPV13(t *testing.T) {
	a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
	token := a.login()
	etag, before := a.etag(), readText(t, a.h.ModelsFile)
	outside := biasFile(t, filepath.Join(t.TempDir(), "ru.json"))
	m := a.model("a", "a.gguf")
	m.Variants = []config.DocVariant{{Name: "ru", LogitBiasFile: outside}}
	resp, raw := a.putAs(token, etag, docJSON(t, m, a.model("b", "b.gguf")))
	e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "config_invalid", "invalid_request_error")
	if !reflect.DeepEqual(e["details"], []any{map[string]any{"field": "models[0].variants[0].logit_bias_file", "message": "file is outside models_dirs"}}) {
		t.Fatalf("error %v", e)
	}
	a.unchanged(before, etag)
	inside := biasFile(t, filepath.Join(a.h.ModelsDir, "ru.json"))
	m.Variants[0].LogitBiasFile = inside
	resp, raw = a.putAs(token, etag, docJSON(t, m, a.model("b", "b.gguf")))
	wantJSON(t, resp, raw, http.StatusOK)
	d := parsedFile(t, a.h.ModelsFile)
	if !reflect.DeepEqual(d.Models[0].Variants, []config.DocVariant{{Name: "ru", LogitBiasFile: inside}}) || d.Models[0].Runtime != "llama" {
		t.Fatalf("file %+v", d.Models[0])
	}
	if m, v, ok := a.live.Load().Resolve("a-ru"); !ok || m.ID != "a" || v == nil || string(v.Bias) != "[[1,false],[2,-5]]" {
		t.Fatalf("catalog: a-ru not resolved")
	}
}

// PV13 до чтения через HTTP: путь вне папок указывает на существующий файл — функция открытия списков его не открывала.
func TestPutVariantsBeforeOpen(t *testing.T) {
	a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
	opened := recordOpens(t)
	etag, before := a.etag(), readText(t, a.h.ModelsFile)
	outside := biasFile(t, filepath.Join(t.TempDir(), "secret.json"))
	for _, file := range []string{outside, a.h.ModelsDir + `\..\..\` + filepath.Base(filepath.Dir(outside)) + `\secret.json`, `\\?\` + outside} {
		m := a.model("a", "a.gguf")
		m.Variants = []config.DocVariant{{Name: "ru", LogitBiasFile: file}}
		for _, bearer := range []string{testAdminKey, a.localLogin()} {
			resp, raw := a.putAs(bearer, etag, docJSON(t, m, a.model("b", "b.gguf")))
			e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "config_invalid", "invalid_request_error")
			if d, _ := e["details"].([]any); len(d) != 1 || d[0].(map[string]any)["field"] != "models[0].variants[0].logit_bias_file" {
				t.Fatalf("%s: %v", file, e)
			}
			if strings.Contains(string(raw), "secret") || strings.Contains(a.logs.String(), "secret.json") {
				t.Fatalf("path leaked: %s", raw)
			}
		}
	}
	if got := opened(); len(got) != 0 {
		t.Fatalf("opened %q", got)
	}
	a.unchanged(before, etag)
}

// Ключ variants в теле PUT: нет ключа — 200; [] — 200; null — 400 с полем models[0].variants, файл и ETag прежние;
// вариант с лишним полем entries — 400.
func TestPutVariantsKeyOmittedOrNull(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		body := docJSON(t, a.model("a", "a.gguf"), a.model("b", "b.gguf"))
		if strings.Contains(body, "variants") || strings.Contains(body, "runtime") {
			t.Fatalf("body %s", body)
		}
		resp, raw := a.put(a.etag(), body)
		wantJSON(t, resp, raw, http.StatusOK)
		if d := parsedFile(t, a.h.ModelsFile); d.Models[0].Variants != nil || d.Models[1].Variants != nil {
			t.Fatalf("file %+v", d)
		}
	})
	t.Run("empty", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		path := strings.ReplaceAll(filepath.Join(a.h.ModelsDir, "a.gguf"), `\`, `\\`)
		resp, raw := a.put(a.etag(), `{"models": [{"id": "a", "path": "`+path+`", "args": [], "profiles": [], "variants": []}]}`)
		wantJSON(t, resp, raw, http.StatusOK)
		if d := parsedFile(t, a.h.ModelsFile); len(d.Models) != 1 || d.Models[0].Variants != nil {
			t.Fatalf("file %+v", d)
		}
	})
	t.Run("null and wrong shapes", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		etag, before := a.etag(), readText(t, a.h.ModelsFile)
		path := strings.ReplaceAll(filepath.Join(a.h.ModelsDir, "a.gguf"), `\`, `\\`)
		file := strings.ReplaceAll(filepath.Join(a.h.ModelsDir, "ru.json"), `\`, `\\`)
		for _, tc := range []struct{ variants, want string }{
			{"null", "invalid request body: models[0].variants must be an array"},
			{"{}", "invalid request body: models[0].variants must be an array"},
			{`"ru"`, "invalid request body: models[0].variants must be an array"},
			{`[{"name": "ru", "logit_bias_file": "` + file + `", "entries": 3}]`, `invalid request body: unknown field "entries"`},
			{`[{"name": "ru", "logit_bias_file": "` + file + `", "hand_only": false}]`, `invalid request body: unknown field "hand_only"`},
			{`[{"name": 1}]`, `invalid request body: field "models[0].variants[0].name" has the wrong type`},
			{`[{"name": "ru"}, "x"]`, `invalid request body: field "models[0].variants[1]" has the wrong type`},
		} {
			for _, second := range []bool{false, true} { // ошибка у второй модели — поле с её номером
				body := `{"models": [{"id": "a", "path": "` + path + `", "args": [], "profiles": [], "variants": ` + tc.variants + `}]}`
				want := tc.want
				if second {
					body = `{"models": [{"id": "b", "path": "` + path + `", "args": [], "profiles": []}, {"id": "a", "path": "` + path +
						`", "args": [], "profiles": [], "variants": ` + tc.variants + `}]}`
					want = strings.ReplaceAll(want, "models[0]", "models[1]")
				}
				resp, raw := a.put(etag, body)
				if e := wantError(t, resp, raw, http.StatusBadRequest, "invalid_request", "invalid_request_error"); e["message"] != want {
					t.Fatalf("%s: %v", tc.variants, e)
				}
			}
		}
		a.unchanged(before, etag)
	})
}

// variantsOptions — v2Options, у модели a два варианта; файлы списков — в отдельной папке моделей рантайма llama.
func variantsOptions(t *testing.T) (testutil.HostOptions, []config.DocVariant) {
	l1 := llamaFolder(t)
	lists := t.TempDir()
	vs := []config.DocVariant{{Name: "ru-soft", LogitBiasFile: biasFile(t, filepath.Join(lists, "soft.json"))},
		{Name: "ru", LogitBiasFile: biasFile(t, filepath.Join(lists, "ban.json"))}}
	return testutil.HostOptions{Stubs: []string{"a.gguf", "b.gguf"}, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '" + l1 + "'\n    models_dirs: ['{models}', '" + lists + "']\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n    variants:\n" +
		"      ru-soft: {logit_bias_file: '" + vs[0].LogitBiasFile + "'}\n      ru: {logit_bias_file: '" + vs[1].LogitBiasFile + "'}\n" +
		"  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n"}, vs
}

// docFromViewGo — тело PUT из ответа GET /api/admin/models по правилам docFromView (logic.js): id, runtime, path, args,
// profiles; variants — только у модели с непустым списком и только name и logit_bias_file.
func docFromViewGo(t *testing.T, view map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, x := range view["models"].([]any) {
		m := x.(map[string]any)
		d := map[string]any{"id": m["id"], "path": m["path"], "args": m["args"]}
		if m["runtime"] != "" {
			d["runtime"] = m["runtime"]
		}
		var profiles []any
		for _, p := range m["profiles"].([]any) {
			pm := p.(map[string]any)
			profiles = append(profiles, map[string]any{"name": pm["name"], "args": pm["args"]})
		}
		d["profiles"] = append([]any{}, profiles...)
		vs, ok := m["variants"].([]any)
		if !ok {
			t.Fatalf("model %v: no variants list", m["id"])
		}
		if len(vs) > 0 {
			var dv []any
			for _, v := range vs {
				vm := v.(map[string]any)
				dv = append(dv, map[string]any{"name": vm["name"], "logit_bias_file": vm["logit_bias_file"]})
			}
			d["variants"] = dv
		}
		out = append(out, d)
	}
	return out
}

// Правка из панели не теряет варианты: тело PUT из GET /api/admin/models, меняются args у соседней модели b или у самой a.
func TestPutKeepsNeighbourVariants(t *testing.T) {
	for _, edit := range []string{"b", "a"} {
		t.Run("edit "+edit, func(t *testing.T) {
			o, vs := variantsOptions(t)
			a := newAdminStack(t, o, fakeBackend(schedtest.New()))
			view, resp := a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
			wantViewVariants := []any{map[string]any{"name": "ru-soft", "logit_bias_file": vs[0].LogitBiasFile,
				"entries": float64(2), "hand_only": false, "problem": ""},
				map[string]any{"name": "ru", "logit_bias_file": vs[1].LogitBiasFile, "entries": float64(2), "hand_only": false,
					"problem": ""}}
			models := view["models"].([]any)
			if got := models[0].(map[string]any)["variants"]; !reflect.DeepEqual(got, wantViewVariants) {
				t.Fatalf("GET variants of a: %v", got)
			}
			if got := models[1].(map[string]any)["variants"]; !reflect.DeepEqual(got, []any{}) {
				t.Fatalf("GET variants of b: %#v", got)
			}
			doc := docFromViewGo(t, view)
			i := 1
			if edit == "a" {
				i = 0
			}
			doc[i]["args"] = []any{"-c", "4096"}
			data, err := json.Marshal(map[string]any{"models": doc})
			if err != nil {
				t.Fatal(err)
			}
			r, raw := a.put(resp.Header.Get("ETag"), string(data))
			wantJSON(t, r, raw, http.StatusOK)
			d := parsedFile(t, a.h.ModelsFile)
			if !reflect.DeepEqual(d.Models[0].Variants, vs) || d.Models[1].Variants != nil || !slices.Equal(d.Models[i].Args, []string{"-c", "4096"}) {
				t.Fatalf("file %+v", d.Models)
			}
			again, _ := a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
			if got := again["models"].([]any)[0].(map[string]any)["variants"]; !reflect.DeepEqual(got, wantViewVariants) {
				t.Fatalf("GET after save: %v", got)
			}
		})
	}
}
