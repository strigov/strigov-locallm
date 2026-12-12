package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/control"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// localLogin — вход по одноразовому коду, как из трея: сессия с ПК (Actor.Local).
func (a *adminStack) localLogin() string {
	a.t.Helper()
	code := a.auth.MintOTP(a.clock.Now())
	resp, body := a.admin(http.MethodPost, "/api/admin/session", `{"otp":"`+code+`"}`, "")
	token, _ := wantJSON(a.t, resp, body, http.StatusOK)["token"].(string)
	if token == "" {
		a.t.Fatalf("login: %s", body)
	}
	return token
}

// putAs — PUT /api/admin/models с Bearer bearer и If-Match.
func (a *adminStack) putAs(bearer, ifMatch, body string) (*http.Response, []byte) {
	a.t.Helper()
	return a.admin(http.MethodPut, "/api/admin/models", body, bearer, "If-Match", ifMatch)
}

// llamaFolder — папка рантайма llama с заглушкой llama-server.exe.
func llamaFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "llama")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server.exe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// bodyJSON — тело PUT с разделом runtimes (nil — ключа нет) и моделями.
func bodyJSON(t *testing.T, runtimes []config.DocRuntime, models ...config.DocModel) string {
	t.Helper()
	m := map[string]any{"models": models}
	if runtimes != nil {
		m["runtimes"] = runtimes
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func parsedFile(t *testing.T, path string) *config.ModelsDoc {
	t.Helper()
	d, errs := config.ParseModels([]byte(readText(t, path)))
	if errs != nil {
		t.Fatal(errs)
	}
	return d
}

// wantLocalOnly — 403 local_session_required; файл и ETag прежние.
func (a *adminStack) wantLocalOnly(resp *http.Response, body []byte, before, etag string) {
	a.t.Helper()
	e := wantError(a.t, resp, body, http.StatusForbidden, "local_session_required", "permission_error")
	if e["message"] != "this change is allowed only from the panel opened from the tray icon on the PC" {
		a.t.Fatalf("error %v", e)
	}
	if readText(a.t, a.h.ModelsFile) != before || a.etag() != etag {
		a.t.Fatal("models.yaml changed")
	}
}

// H20, AC5: изменённый раздел runtimes — сессия по коду 200 и файл версии 2; сессия по ключу и ключ как Bearer — 403.
func TestH20RuntimesLocalOnly(t *testing.T) {
	a := newAdminStack(t, adminHostOptions(), fakeBackend(schedtest.New()))
	etag, before := a.etag(), readText(t, a.h.ModelsFile)
	im := *a.live.Load().ModelsDoc.Implicit
	rts := []config.DocRuntime{im, {ID: "n", Kind: "llama", Dir: llamaFolder(t)}}
	body := bodyJSON(t, rts, a.model("a", "a.gguf", "-c", "8192"), a.model("b", "b.gguf", "-c", "4096"))
	for _, bearer := range []string{a.login(), testAdminKey} {
		resp, raw := a.putAs(bearer, etag, body)
		a.wantLocalOnly(resp, raw, before, etag)
		if _, ok := a.live.Load().Runtime("n"); ok {
			t.Fatal("catalog has the runtime after 403")
		}
	}
	resp, raw := a.putAs(a.localLogin(), etag, body)
	wantJSON(t, resp, raw, http.StatusOK)
	if r, ok := a.live.Load().Runtime("n"); !ok || !r.Available || r.Kind != "llama" {
		t.Fatalf("catalog runtime n %+v %v", r, ok)
	}
	if v, _ := a.getModelsAs(testAdminKey); runtimeView(v, "n") == nil || runtimeView(v, "n")["available"] != true {
		t.Fatalf("view runtimes %v", v["runtimes"])
	}
	d := parsedFile(t, a.h.ModelsFile)
	if d.Version != 2 || len(d.Runtimes) != 2 || d.Runtimes[0].ID != "llama" || d.Runtimes[1].ID != "n" || d.Models[0].Runtime != "llama" {
		t.Fatalf("file %+v", d)
	}
	if !strings.Contains(a.logs.String(), `msg="runtimes changed" actor=admin_api added=n removed="" changed=""`) {
		t.Fatalf("log:\n%s", a.logs.String())
	}
}

// H31 (в): "runtimes": [] от сессии по ключу — 403.
func TestH31cEmptyRuntimesForbidden(t *testing.T) {
	a := newAdminStack(t, adminHostOptions(), fakeBackend(schedtest.New()))
	etag, before := a.etag(), readText(t, a.h.ModelsFile)
	for _, bearer := range []string{testAdminKey, a.login()} {
		resp, raw := a.putAs(bearer, etag, `{"runtimes": [], "models": []}`)
		a.wantLocalOnly(resp, raw, before, etag)
	}
}

// v2Options — models.yaml версии 2: рантаймы llama (папки моделей — каталог моделей) и b, модели a и b рантайма llama.
func v2Options(t *testing.T) testutil.HostOptions {
	l1, l2 := llamaFolder(t), llamaFolder(t)
	return testutil.HostOptions{Stubs: []string{"a.gguf", "b.gguf", "c.gguf"}, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '" + l1 + "'\n    models_dirs: ['{models}']\n" +
		"  b:\n    kind: llama\n    dir: '" + l2 + "'\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n"}
}

// ПР5 через HTTP: ключа runtimes нет — рантаймы прежние; [] от сессии с ПК — раздел удалён (п. 17); null — 400.
func TestPutBodyRuntimesKeyPresence(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		before := parsedFile(t, a.h.ModelsFile)
		resp, raw := a.put(a.etag(), docJSON(t, a.model("a", "a.gguf", "-c", "2048"), a.model("b", "b.gguf")))
		wantJSON(t, resp, raw, http.StatusOK)
		after := parsedFile(t, a.h.ModelsFile)
		if !reflect.DeepEqual(after.Runtimes, before.Runtimes) || after.Models[0].Runtime != "llama" || after.Models[1].Runtime != "llama" {
			t.Fatalf("file %+v", after)
		}
	})
	t.Run("empty from the PC", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		token := a.localLogin()
		etag := a.etag()
		resp, raw := a.putAs(token, etag, `{"runtimes": [], "models": [`+docJSON(t, a.model("a", "a.gguf"))[11:])
		e := wantError(t, resp, raw, http.StatusUnprocessableEntity, "config_invalid", "invalid_request_error")
		if !reflect.DeepEqual(e["details"], []any{map[string]any{"field": "models[0].runtime", "message": "runtime is not defined in runtimes"}}) {
			t.Fatalf("model of a removed runtime: %v", e)
		}
		resp, raw = a.putAs(token, etag, `{"runtimes": [], "models": []}`)
		wantJSON(t, resp, raw, http.StatusOK)
		if d := parsedFile(t, a.h.ModelsFile); d.Version != 2 || d.Runtimes != nil || d.Models != nil {
			t.Fatalf("file %+v", d)
		}
	})
	t.Run("null and not an array", func(t *testing.T) {
		a := newAdminStack(t, v2Options(t), fakeBackend(schedtest.New()))
		token := a.localLogin()
		etag, before := a.etag(), readText(t, a.h.ModelsFile)
		for _, v := range []string{"null", "{}", `"x"`, "1"} {
			resp, raw := a.putAs(token, etag, `{"runtimes": `+v+`, "models": []}`)
			e := wantError(t, resp, raw, http.StatusBadRequest, "invalid_request", "invalid_request_error")
			if e["message"] != "invalid request body: runtimes must be an array" {
				t.Fatalf("%s: %v", v, e)
			}
		}
		resp, raw := a.putAs(token, etag, `{"runtimes": [{"id": "x", "kind": "llama", "dir": "C:\\x", "port": 1}], "models": []}`)
		if e := wantError(t, resp, raw, http.StatusBadRequest, "invalid_request", "invalid_request_error"); e["message"] != `invalid request body: unknown field "port"` {
			t.Fatalf("unknown runtime key: %v", e)
		}
		if readText(t, a.h.ModelsFile) != before || a.etag() != etag || strings.Contains(a.logs.String(), "models applied") {
			t.Fatal("models.yaml or catalog changed")
		}
	})
}

// recHeaders — HeaderCache шлюза, записывающий вызовы Ready по порядку.
type recHeaders struct {
	mu    sync.Mutex
	calls []string
	info  map[string]gguf.Info
}

func (r *recHeaders) Ready(p string) (gguf.Info, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, p)
	in, ok := r.info[p]
	return in, ok
}

func (r *recHeaders) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// ПР8 через обработчики: модели Strata и недоступного рантайма не читают заголовки GGUF ни в /models, /v1/models, ни в
// GET /api/admin/models; input_modalities Strata — по Vision.
func TestStrataModelsNoGGUFReadsViaGET(t *testing.T) {
	h := testutil.NewHostDir(t, testutil.HostOptions{Stubs: []string{"a.gguf", "b.gguf"}})
	testutil.FakeStrata(t, filepath.Join(h.Dir, "strata"))
	testutil.RunConfig(t, filepath.Join(h.Dir, "strata", "f.json"), []string{"--kv", "int8"}, false)
	testutil.RunConfig(t, filepath.Join(h.Dir, "strata", "v.json"), []string{"--kv", "int8"}, true)
	h.WriteModelsText(t, "version: 2\nruntimes:\n  llama:\n    kind: llama\n    dir: '"+llamaFolder(t)+"'\n    models_dirs: ['{models}']\n"+
		"  s:\n    kind: strata\n    dir: '{dir}\\strata'\n  gone:\n    kind: llama\n    dir: '{dir}\\gone'\n"+
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n"+
		"  f:\n    runtime: s\n    path: '{dir}\\strata\\f.json'\n    args: ['--max-context', '8192']\n"+
		"  v:\n    runtime: s\n    path: '{dir}\\strata\\v.json'\n    args: ['--max-context', '8192']\n"+
		"  g:\n    runtime: gone\n    path: '{models}\\b.gguf'\n")
	cfg, err := config.Load(h.Config)
	if err != nil {
		t.Fatal(err)
	}
	aPath := filepath.Join(h.ModelsDir, "a.gguf")
	headers := &recHeaders{info: map[string]gguf.Info{aPath: {ContextTrain: 131072, EmbeddingLen: 4096}}}
	var mu sync.Mutex
	var gets []string
	takeGets := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := gets
		gets = nil
		return out
	}
	a := &adminStack{h: h, clock: &fakeClock{t: time.Now()}}
	b := schedtest.New()
	setup := func(s *server) {
		a.cache = gguf.NewCache(0)
		a.ctl = control.New(control.Options{Live: s.live, Sched: s.sched, Logs: b, Cache: a.cache, Log: s.log,
			HeaderGet: func(c *gguf.Cache, ctx context.Context, p string) (gguf.Info, error) {
				mu.Lock()
				gets = append(gets, p)
				mu.Unlock()
				return c.Get(ctx, p)
			}})
		a.auth = control.NewAuth([][]byte{[]byte(testAdminKey)}, s.log)
		WithAdmin(a.ctl, a.auth)(s)
		WithHeaders(headers)(s)
		s.now = a.clock.Now
	}
	a.stack = newStack(t, cfg, b, b, setup)
	modalities := func(path, id string) any {
		it := itemByID(getJSON(t, a.stack, path), id)
		if it == nil {
			t.Fatalf("%s: no %s", path, id)
		}
		arch, _ := it["architecture"].(map[string]any)
		return arch["input_modalities"]
	}
	adminGets := func() {
		t.Helper()
		v, _ := a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
		g := takeGets()
		if len(g) == 0 || slices.ContainsFunc(g, func(p string) bool { return p != aPath }) {
			t.Fatalf("Get calls %q", g)
		}
		for _, m := range v["models"].([]any) { // у моделей Strata info — объект §10.2 из run-конфига, не заголовок GGUF
			mm := m.(map[string]any)
			var want any
			switch mm["id"] {
			case "a":
				continue
			case "f":
				want = map[string]any{"kind": "strata", "model_name": "m", "context": float64(8192), "vision": false}
			case "v":
				want = map[string]any{"kind": "strata", "model_name": "m", "context": float64(8192), "vision": true}
			}
			if !reflect.DeepEqual(mm["info"], want) {
				t.Fatalf("model %v: info %v, want %v", mm["id"], mm["info"], want)
			}
		}
	}
	// (1) ничего не загружено.
	for _, path := range []string{"/models", "/v1/models"} {
		if m := modalities(path, "f"); !reflect.DeepEqual(m, []any{"text"}) {
			t.Fatalf("%s f: %v", path, m)
		}
		if m := modalities(path, "v"); !reflect.DeepEqual(m, []any{"text", "image"}) {
			t.Fatalf("%s v: %v", path, m)
		}
	}
	if c := headers.take(); c != nil {
		t.Fatalf("Ready calls %q", c)
	}
	takeGets()
	adminGets()
	// (2) загружена модель llama.
	a.loadWait("a")
	headers.take()
	for _, path := range []string{"/models", "/v1/models"} {
		if ct, embd := metaOf(t, a.stack, path, "a"); ct != float64(131072) || embd != float64(4096) {
			t.Fatalf("%s meta %v %v", path, ct, embd)
		}
	}
	if c := headers.take(); !reflect.DeepEqual(c, []string{aPath, aPath}) {
		t.Fatalf("Ready calls %q", c)
	}
	// (3) загружена модель Strata.
	a.loadWait("f")
	headers.take()
	for _, path := range []string{"/models", "/v1/models"} {
		if ct, embd := metaOf(t, a.stack, path, "f"); ct != float64(0) || embd != float64(0) {
			t.Fatalf("%s meta %v %v", path, ct, embd)
		}
	}
	if c := headers.take(); c != nil {
		t.Fatalf("Ready calls %q", c)
	}
	takeGets()
	adminGets()
}

// P48, п. 15 F2: файл версии 1 с неявным рантаймом; первое сохранение телом по правилам docFromView — версия 2;
// GET отдаёт runtimes и runtime моделей; второе сохранение с новой моделью рантайма newModelRuntime — 200.
func TestPanelSecondSaveAfterMigration(t *testing.T) {
	a := newAdminStack(t, adminHostOptions(), fakeBackend(schedtest.New()))
	fromView := func(v map[string]any) []map[string]any { // docFromView: id, runtime (если есть), path, args, profiles
		var out []map[string]any
		for _, m := range v["models"].([]any) {
			mm := m.(map[string]any)
			d := map[string]any{"id": mm["id"], "path": mm["path"], "args": mm["args"], "profiles": []any{}}
			if rt, ok := mm["runtime"].(string); ok && rt != "" {
				d["runtime"] = rt
			}
			out = append(out, d)
		}
		return out
	}
	v, resp := a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
	if !reflect.DeepEqual(idKinds(v), [][2]any{{"llama", "llama"}}) { // элемент целиком (§10.2, F6) — TestH19ModelsView
		t.Fatalf("runtimes %v", v["runtimes"])
	}
	body, _ := json.Marshal(map[string]any{"models": fromView(v)})
	r, raw := a.put(resp.Header.Get("ETag"), string(body))
	wantJSON(t, r, raw, http.StatusOK)
	if d := parsedFile(t, a.h.ModelsFile); d.Version != 2 || len(d.Runtimes) != 1 || d.Runtimes[0].ID != "llama" {
		t.Fatalf("file %+v", d)
	}
	v, resp = a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
	if !reflect.DeepEqual(idKinds(v), [][2]any{{"llama", "llama"}}) { // элемент целиком (§10.2, F6) — TestH19ModelsView
		t.Fatalf("runtimes %v", v["runtimes"])
	}
	for _, m := range v["models"].([]any) {
		if m.(map[string]any)["runtime"] != "llama" {
			t.Fatalf("model %v", m)
		}
	}
	// newModelRuntime: единственный рантайм вида llama.
	var newRT string
	for _, r := range v["runtimes"].([]any) {
		if rr := r.(map[string]any); rr["kind"] == "llama" {
			newRT, _ = rr["id"].(string)
		}
	}
	models := append(fromView(v), map[string]any{"id": "c", "runtime": newRT, "path": filepath.Join(a.h.ModelsDir, "c.gguf"), "args": []string{}, "profiles": []any{}})
	body, _ = json.Marshal(map[string]any{"models": models})
	r, raw = a.put(resp.Header.Get("ETag"), string(body))
	wantJSON(t, r, raw, http.StatusOK)
	if d := parsedFile(t, a.h.ModelsFile); len(d.Models) != 3 || d.Models[2].ID != "c" || d.Models[2].Runtime != "llama" {
		t.Fatalf("file %+v", d)
	}
}

// idKinds — пары (id, kind) элементов runtimes ответа GET /api/admin/models.
func idKinds(v map[string]any) [][2]any {
	var out [][2]any
	for _, r := range v["runtimes"].([]any) {
		rr := r.(map[string]any)
		out = append(out, [2]any{rr["id"], rr["kind"]})
	}
	return out
}
