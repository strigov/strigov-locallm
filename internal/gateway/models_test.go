package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
)

func getJSON(t *testing.T, st *stack, path string) map[string]any {
	t.Helper()
	resp, body := st.authed(http.MethodGet, path, "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s: %d %q %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return v
}

func readGolden(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "routermode", name))
	if err != nil {
		t.Fatalf("golden %s (P0-REF, plan 1 Ф5): %v", name, err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	return v
}

// provisionalGoldens — эталоны, помеченные provisional в testdata/routermode/README.md (план 1 Ф5 Step 11):
// строка таблицы "| <файл> | <что снято> | true — <причина> |"; файл → текст ячейки. Непомеченный эталон в карту не попадает.
func provisionalGoldens(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "routermode", "README.md"))
	if err != nil {
		t.Fatalf("testdata/routermode/README.md (P0-REF, plan 1 Ф5): %v", err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		cells := strings.Split(strings.TrimSpace(line), "|") // "| a | b | c |" → ["", a, b, c, ""]
		if len(cells) != 5 {
			continue
		}
		file, flag := strings.Trim(strings.TrimSpace(cells[1]), "`"), strings.TrimSpace(cells[3])
		if strings.HasPrefix(flag, "true") {
			out[file] = flag
		}
	}
	return out
}

func items(body map[string]any) []map[string]any {
	arr, _ := body["data"].([]any)
	var out []map[string]any
	for _, x := range arr {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func itemByID(body map[string]any, id string) map[string]any {
	for _, it := range items(body) {
		if it["id"] == id {
			return it
		}
	}
	return nil
}

func statusOf(item map[string]any) map[string]any {
	m, _ := item["status"].(map[string]any)
	return m
}

// goldenItem — элемент эталона для статуса; nil — в эталоне нет элемента этого статуса.
func goldenItem(body map[string]any, status string) map[string]any {
	for _, it := range items(body) {
		st := statusOf(it)
		switch status {
		case "failed": // модель «неудачи» P0-REF — big-oom или broken; признак — что-то кроме value: unloaded
			if (it["id"] == "big-oom" || it["id"] == "broken") &&
				(st["failed"] == true || st["exit_code"] != nil || (st["value"] != nil && st["value"] != "unloaded")) {
				return it
			}
		case "unloaded":
			if st["value"] == "unloaded" && (st["failed"] == nil || st["failed"] == false) {
				return it
			}
		default:
			if st["value"] == status {
				return it
			}
		}
	}
	return nil
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	}
	return fmt.Sprintf("%T", v)
}

// zeroOf — нулевое значение JSON-типа эталона (§9.4: поле без аналога у нас).
func zeroOf(v any) any {
	switch t := v.(type) {
	case string:
		return ""
	case float64:
		return 0
	case bool:
		return false
	case []any:
		return []any{}
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[k] = zeroOf(x)
		}
		return m
	}
	return nil
}

// shapeDiff сравнивает ключи и JSON-типы ours с эталоном и накапливает поправку; несовместимые типы — в errs.
func shapeDiff(ours, golden map[string]any, prefix string, allowExtra map[string]bool, p *fieldPatch, errs *[]string) {
	for k, gv := range golden {
		ov, ok := ours[k]
		if !ok {
			if p.add == nil {
				p.add = map[string]any{}
			}
			p.add[prefix+k] = zeroOf(gv)
			continue
		}
		gk, ok2 := jsonKind(gv), jsonKind(ov)
		switch {
		case gk == "null" || ok2 == "null":
		case gk != ok2:
			*errs = append(*errs, fmt.Sprintf("%s%s: ours %s, router mode %s", prefix, k, ok2, gk))
		case gk == "object":
			shapeDiff(ov.(map[string]any), gv.(map[string]any), prefix+k+".", allowExtra, p, errs)
		}
	}
	for k := range ours {
		if _, ok := golden[k]; !ok && !allowExtra[prefix+k] {
			p.drop = append(p.drop, prefix+k)
		}
	}
	slices.Sort(p.drop)
}

func without(m map[string]any, key string) map[string]any {
	c := maps.Clone(m)
	delete(c, key)
	return c
}

// shapeStack — модели a, b, c: c failed (Fail), b loaded; затем a loading (Gate). Снимки до и после.
func shapeStack(t *testing.T) (st *stack, s1, s2 map[bool]map[string]any) {
	t.Helper()
	b := schedtest.New()
	b.SetPlan("c", schedtest.Plan{Fail: true})
	st = newStack(t, schedtest.Config("a", "b", "c"), b, b)
	if err := st.sched.Load("c"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseEmpty && len(sn.Failed) == 1
	})
	if err := st.sched.Load("b"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "b"
	})
	s1 = map[bool]map[string]any{false: getJSON(t, st, "/models"), true: getJSON(t, st, "/v1/models")}
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	b.SetPlan("a", schedtest.Plan{Gate: gate})
	if err := st.sched.Load("a"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "a"
	})
	s2 = map[bool]map[string]any{false: getJSON(t, st, "/models"), true: getJSON(t, st, "/v1/models")}
	return st, s1, s2
}

func TestG7ModelsMatchRouterMode(t *testing.T) {
	prov := provisionalGoldens(t)
	_, s1, s2 := shapeStack(t)
	cases := []struct {
		status, file, id string
		snap             map[bool]map[string]any
	}{
		{"loaded", "models_loaded.json", "b", s1},
		{"unloaded", "models_unloaded.json", "a", s1},
		{"failed", "models_failed.json", "c", s1},
		{"loading", "models_loading.json", "a", s2},
	}
	var literal strings.Builder
	for _, v1 := range []bool{false, true} {
		name, prefix := "modelsShape", ""
		allow := map[string]bool{}
		if v1 {
			name, prefix = "v1ModelsShape", "v1_"
			allow["context_length"] = true // расширение §9.3
		}
		patches := map[string]fieldPatch{}
		for _, c := range cases {
			t.Run(prefix+c.status, func(t *testing.T) {
				g := goldenItem(readGolden(t, prefix+c.file), c.status)
				if g == nil {
					if why, ok := prov[prefix+c.file]; ok {
						t.Skipf("%s%s has no %s item; README marks it provisional (%s); re-run after P0-REF", prefix, c.file, c.status, why)
					}
					t.Fatalf("%s%s has no %s item and is not marked provisional in testdata/routermode/README.md: router mode shape is incompatible with G7", prefix, c.file, c.status)
				}
				o := itemByID(c.snap[v1], c.id)
				if o == nil {
					t.Fatalf("our body has no item %q", c.id)
				}
				var p fieldPatch
				var errs []string
				shapeDiff(o, g, "", allow, &p, &errs)
				if c.status == "failed" {
					if gv := statusOf(g)["value"]; gv != failedValue {
						errs = append(errs, fmt.Sprintf("status.value of a failed model: ours %q, router mode %v; set var failedValue = %q", failedValue, gv, fmt.Sprint(gv)))
					}
				}
				for _, e := range errs {
					t.Errorf("%s: %s (fix modelsBody in models.go)", name, e)
				}
				if len(p.add) > 0 || len(p.drop) > 0 {
					patches[c.status] = p
				}
			})
		}
		var top fieldPatch
		var errs []string
		shapeDiff(without(s1[v1], "data"), without(readGolden(t, prefix+"models_loaded.json"), "data"), "", nil, &top, &errs)
		for _, e := range errs {
			t.Errorf("%s top level: %s", name, e)
		}
		if len(top.add) > 0 || len(top.drop) > 0 {
			patches["_top"] = top
		}
		if len(patches) > 0 {
			fmt.Fprintf(&literal, "var %s = map[string]fieldPatch{\n", name)
			for _, k := range slices.Sorted(maps.Keys(patches)) {
				fmt.Fprintf(&literal, "\t%q: {add: %#v, drop: %#v},\n", k, patches[k].add, patches[k].drop)
			}
			literal.WriteString("}\n")
		}
	}
	if literal.Len() > 0 {
		t.Fatalf("/models shape differs from router mode; replace the declarations in internal/gateway/shape.go with:\n%s", literal.String())
	}
}

func TestModelsBodyValues(t *testing.T) {
	// значения наших полей — без поправок формы router mode (их проверяет G7)
	saved, savedV1 := modelsShape, v1ModelsShape
	modelsShape, v1ModelsShape = map[string]fieldPatch{}, map[string]fieldPatch{}
	t.Cleanup(func() { modelsShape, v1ModelsShape = saved, savedV1 })
	st, s1, _ := shapeStack(t)
	m := s1[false]
	var ids []string
	for _, it := range items(m) {
		ids = append(ids, fmt.Sprint(it["id"]))
	}
	if !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("ids %v, want config order a, b, c", ids)
	}
	bi := itemByID(m, "b")
	if bi["path"] != `C:\models\b.gguf` || statusOf(bi)["value"] != "loaded" {
		t.Fatalf("loaded item %v", bi)
	}
	if s := statusOf(itemByID(m, "c")); s["value"] != failedValue || s["failed"] != true || s["exit_code"] != float64(1) {
		t.Fatalf("failed item status %v", s)
	}
	if s := statusOf(itemByID(m, "a")); s["value"] != "unloaded" {
		t.Fatalf("unloaded item status %v", s)
	}
	v := s1[true]
	if v["object"] != "list" {
		t.Fatalf("/v1/models %v", v)
	}
	for id, want := range map[string]string{"a": "unloaded", "b": "loaded", "c": failedValue} {
		it := itemByID(v, id)
		if it["object"] != "model" || it["owned_by"] != "locallm" || it["created"] != float64(st.srv.started.Unix()) ||
			it["context_length"] != float64(4096) || statusOf(it)["value"] != want {
			t.Fatalf("/v1/models item %s: %v", id, it)
		}
	}
}

// F2-D6 + §8.4 v3: status.args содержит только ["--ctx-size", "<N>"] (при ContextLength > 0); прочий argv клиенту не уходит.
func TestModelsHideArgv(t *testing.T) {
	_, s1, s2 := shapeStack(t)
	want := []any{"--ctx-size", "4096"}
	for _, snap := range []map[bool]map[string]any{s1, s2} {
		for _, v1 := range []bool{false, true} {
			for _, it := range items(snap[v1]) {
				if raw, ok := statusOf(it)["args"].([]any); !ok || !slices.Equal(raw, want) {
					t.Fatalf("v1=%v, item %v: status.args=%v, want %v", v1, it, statusOf(it)["args"], want)
				}
			}
		}
	}
}

func TestModelsContextLengthMatchesV1(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "llama-server.exe")
	model := filepath.Join(dir, "model.gguf")
	for _, path := range []string{exe, model} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "locallm.yaml")
	yaml := fmt.Sprintf("llama:\n  server_exe: %q\n  default_args: []\nmodels:\n  a:\n    path: %q\n    args: ['-c', '16384']\n  b:\n    path: %q\n", exe, model, model)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st := newStack(t, cfg, schedtest.New(), nil)
	loadAndWait(t, st, "a")
	models := getJSON(t, st, "/models")
	meta, ok := itemByID(models, "a")["meta"].(map[string]any)
	if !ok {
		t.Fatal("loaded model has no meta object")
	}
	v1 := getJSON(t, st, "/v1/models")
	if want := itemByID(v1, "a")["context_length"]; want != float64(16384) || meta["n_ctx"] != want {
		t.Fatalf("meta.n_ctx %v, context_length %v; want 16384", meta["n_ctx"], want)
	}
	v1Meta, ok := itemByID(v1, "a")["meta"].(map[string]any)
	if !ok || v1Meta["n_ctx"] != float64(16384) {
		t.Fatalf("/v1/models meta %v; want n_ctx 16384", itemByID(v1, "a")["meta"])
	}
	if _, exists := itemByID(v1, "b")["meta"]; exists {
		t.Fatal("/v1/models: unloaded model acquired a meta object")
	}
	if _, exists := itemByID(models, "b")["meta"]; exists {
		t.Fatal("unloaded model acquired a meta object")
	}
}

func TestModelsInputModalities(t *testing.T) {
	const projector = `C:\private-projector\projection-secret.gguf`
	cases := []struct {
		name           string
		defaults, args []string
		image          bool
	}{
		{name: "text"},
		{name: "mmproj", args: []string{"--mmproj", projector}, image: true},
		{name: "mm", args: []string{"-mm", projector}, image: true},
		{name: "mmproj equals", args: []string{"--mmproj=" + projector}, image: true},
		{name: "no mmproj", args: []string{"--no-mmproj"}},
		{name: "defaults mmproj", defaults: []string{"--mmproj", projector}, image: true},
		{name: "defaults mm", defaults: []string{"-mm", projector}, image: true},
		{name: "defaults mmproj equals", defaults: []string{"--mmproj=" + projector}, image: true},
		{name: "default projector with model args", defaults: []string{"--mmproj", projector}, args: []string{"--no-webui"}, image: true},
		{name: "model projector with default args", defaults: []string{"--no-webui"}, args: []string{"--mmproj", projector}, image: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := schedtest.Config("a", "b", "c", "d")
			for i := range cfg.Models {
				cfg.Models[i].RT = config.LlamaRuntimeSpec(cfg.Llama.ServerExe, c.defaults)
				cfg.Models[i].Args = append([]string{"-c", "16384"}, c.args...)
				cfg.Models[i].ContextLength = 16384
			}
			b := schedtest.New()
			b.SetPlan("c", schedtest.Plan{Fail: true})
			gate := make(chan struct{})
			defer close(gate)
			b.SetPlan("d", schedtest.Plan{Gate: gate})
			st := newStack(t, cfg, b, b)
			if err := st.sched.Load("c"); err != nil {
				t.Fatal(err)
			}
			schedtest.Eventually(t, 5*time.Second, func() bool {
				sn := st.sched.Snapshot()
				return sn.Phase == scheduler.PhaseEmpty && len(sn.Failed) == 1
			})
			loadAndWait(t, st, "a")
			check := func() {
				t.Helper()
				want := []any{"text"}
				if c.image {
					want = append(want, "image")
				}
				for _, path := range []string{"/models", "/v1/models"} {
					resp, body := st.authed(http.MethodGet, path, "")
					if resp.StatusCode != 200 {
						t.Fatalf("GET %s: %d %s", path, resp.StatusCode, body)
					}
					var catalog map[string]any
					if err := json.Unmarshal(body, &catalog); err != nil {
						t.Fatal(err)
					}
					for _, item := range items(catalog) {
						arch, _ := item["architecture"].(map[string]any)
						got, ok := arch["input_modalities"].([]any)
						if !ok || !slices.Equal(got, want) {
							t.Fatalf("GET %s: model %v modalities %v, want %v", path, item["id"], got, want)
						}
						if meta, ok := item["meta"].(map[string]any); ok && meta["n_ctx"] != float64(16384) {
							t.Fatalf("GET %s: model %v meta.n_ctx %v, want 16384", path, item["id"], meta["n_ctx"])
						}
						if args, ok := statusOf(item)["args"].([]any); !ok || !slices.Equal(args, []any{"--ctx-size", "16384"}) {
							t.Fatalf("GET %s: model %v status.args=%v, want [--ctx-size 16384]", path, item["id"], statusOf(item)["args"])
						}
					}
					for _, private := range []string{cfg.Llama.ServerExe, projector, "projection-secret.gguf", "--mmproj", "-mm", "--no-mmproj", "--no-webui"} {
						encoded, _ := json.Marshal(private)
						if strings.Contains(string(body), strings.Trim(string(encoded), `"`)) {
							t.Fatalf("GET %s leaked an argument or path: %q", path, private)
						}
					}
					for _, m := range cfg.Models {
						encoded, _ := json.Marshal(m.Path)
						if strings.Contains(string(body), strings.Trim(string(encoded), `"`)) {
							t.Fatalf("GET %s leaked a model path", path)
						}
					}
				}
			}
			check() // loaded, unloaded, failed
			if err := st.sched.Load("d"); err != nil {
				t.Fatal(err)
			}
			schedtest.Eventually(t, 5*time.Second, func() bool {
				sn := st.sched.Snapshot()
				return sn.Phase == scheduler.PhaseLoading && sn.Current == "d"
			})
			check() // loading
		})
	}
}

func TestG8ModelsRespondInstantlyDuringLoad(t *testing.T) {
	st, _ := newRealStack(t, map[string][]string{"a": {"--loading", "5s"}}, nil)
	st.authed(http.MethodGet, "/models", "") // прогрев: первый запрос не замеряется
	start := time.Now()
	resp, body := st.authed(http.MethodPost, "/models/load", `{"model":"a"}`)
	if d := time.Since(start); resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"success":true}` || d > 100*time.Millisecond {
		t.Fatalf("POST /models/load: %d %s in %v (limit 100ms)", resp.StatusCode, body, d)
	}
	for i := range 50 {
		t0 := time.Now()
		resp, body := st.authed(http.MethodGet, "/models", "")
		if d := time.Since(t0); resp.StatusCode != 200 || d > 50*time.Millisecond {
			t.Fatalf("GET /models #%d: %d in %v (limit 50ms): %s", i, resp.StatusCode, d, body)
		}
	}
	if sn := st.sched.Snapshot(); sn.Phase != scheduler.PhaseLoading || sn.Current != "a" {
		t.Fatalf("the load must still be running: %+v", sn)
	}
}

func TestG14LoadDuringLoadingShowsBothLoading(t *testing.T) {
	st, _ := newRealStack(t, map[string][]string{"a": {"--loading", "5s"}}, nil)
	for _, m := range []string{"a", "b"} {
		resp, body := st.authed(http.MethodPost, "/models/load", fmt.Sprintf(`{"model":%q}`, m))
		if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"success":true}` {
			t.Fatalf("load %s: %d %s", m, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/models", "/v1/models"} {
		v := getJSON(t, st, path)
		for _, id := range []string{"a", "b"} {
			if got := statusOf(itemByID(v, id))["value"]; got != "loading" {
				t.Fatalf("%s: %s is %v, want loading", path, id, got)
			}
		}
	}
}

// propsHandler — upstream с GET /props; seen получает "<метод> <путь и query> auth=<Authorization>".
func propsHandler(seen chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- fmt.Sprintf("%s %s auth=%q", r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"chat_template":"tmpl"}`)
	})
}

func loadAndWait(t *testing.T, st *stack, model string) {
	t.Helper()
	if err := st.sched.Load(model); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == model
	})
}

func TestPropsForwardsToLoadedModel(t *testing.T) {
	seen := make(chan string, 4)
	b := schedtest.New()
	b.SetPlan("a", schedtest.Plan{Handler: propsHandler(seen)})
	st := newStack(t, schedtest.Config("a", "b"), b, b)
	loadAndWait(t, st, "a")
	for _, path := range []string{"/props?model=a&autoload=false"} {
		resp, body := st.authed(http.MethodGet, path, "")
		if resp.StatusCode != 200 || string(body) != `{"chat_template":"tmpl"}` {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, body)
		}
		if got, want := <-seen, fmt.Sprintf("GET %s auth=%q", path, ""); got != want {
			t.Fatalf("upstream saw %q, want %q", got, want)
		}
	}
	resp, body := st.authed(http.MethodGet, "/props", "")
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"role":"router","models_autoload":true}` {
		t.Fatalf("GET /props: %d %s", resp.StatusCode, body)
	}
	if len(seen) != 0 {
		t.Fatalf("GET /props reached upstream: %s", <-seen)
	}
	resp, body = st.authed(http.MethodPost, "/props", "")
	wantError(t, resp, body, 405, "method_not_allowed", "invalid_request_error")
	schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 }) // Lease возвращены
}

func TestPropsNeverLoads(t *testing.T) {
	b := schedtest.New()
	st := newStack(t, schedtest.Config("a", "b"), b, b)
	notLoaded := func(path, model string) {
		t.Helper()
		before := st.sched.Snapshot()
		resp, body := st.authed(http.MethodGet, path, "")
		e := wantError(t, resp, body, 502, "upstream_error", "server_error")
		if want := fmt.Sprintf("llama-server for %q is unreachable: model is not loaded", model); e["message"] != want {
			t.Fatalf("message %v, want %q", e["message"], want)
		}
		sn := st.sched.Snapshot()
		if sn.Phase != before.Phase || sn.Gen != before.Gen || sn.Current != before.Current || sn.Target != before.Target ||
			len(sn.Queue) != len(before.Queue) {
			t.Fatalf("GET %s changed the scheduler: %+v -> %+v", path, before, sn)
		}
	}
	notLoaded("/props?model=a&autoload=false", "a") // Empty
	notLoaded("/props?model=a&autoload=true", "a")  // autoload клиента ничего не меняет
	{
		before := st.sched.Snapshot()
		resp, body := st.authed(http.MethodGet, "/props", "")
		if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"role":"router","models_autoload":true}` {
			t.Fatalf("GET /props: %d %s", resp.StatusCode, body)
		}
		sn := st.sched.Snapshot()
		if sn.Phase != before.Phase || sn.Gen != before.Gen || sn.Current != before.Current || sn.Target != before.Target ||
			len(sn.Queue) != len(before.Queue) || sn.Inflight != 0 {
			t.Fatalf("GET /props changed the scheduler: %+v -> %+v", before, sn)
		}
	}
	resp, body := st.authed(http.MethodGet, "/props?model=zz&autoload=false", "")
	wantError(t, resp, body, 404, "model_not_found", "invalid_request_error")
	if s := b.Starts(); len(s) != 0 {
		t.Fatalf("starts %v", s)
	}

	gate := make(chan struct{})
	b.SetPlan("a", schedtest.Plan{Gate: gate})
	if err := st.sched.Load("a"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool { return st.sched.Snapshot().Phase == scheduler.PhaseLoading })
	notLoaded("/props?model=a&autoload=false", "a") // Loading
	close(gate)
	schedtest.Eventually(t, 5*time.Second, func() bool { return st.sched.Snapshot().Phase == scheduler.PhaseReady })
	notLoaded("/props?model=b&autoload=false", "b") // Ready с другой моделью

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l, err := st.sched.Acquire(ctx, "a", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.sched.Load("b"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Phase == scheduler.PhaseDraining })
	notLoaded("/props?model=a&autoload=false", "a") // Draining: новых Lease старому поколению нет
	l.Release()
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "b"
	})
	if s := b.Starts(); !slices.Equal(s, []string{"a", "b"}) {
		t.Fatalf("starts %v, want only the explicit loads", s)
	}
}

// Как G13: Lease выдан, поколение вышло из обслуживания до проксирования — 502, в upstream запрос не уходит.
func TestPropsStaleLease(t *testing.T) {
	seen := make(chan string, 4)
	granted, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func(*http.Request) { once.Do(func() { close(granted); <-release }) }
	b := schedtest.New()
	b.SetPlan("a", schedtest.Plan{Handler: propsHandler(seen)})
	st := newStack(t, schedtest.Config("a"), b, b, withAfterGrant(hook))
	loadAndWait(t, st, "a")
	done := make(chan sent, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, st.url+"/props?model=a&autoload=false", nil)
		if err != nil {
			done <- sent{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+testKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- sent{err: err}
			return
		}
		done <- sent{code: resp.StatusCode, body: readAll(resp)}
	}()
	select {
	case <-granted:
	case <-time.After(5 * time.Second):
		t.Fatal("GET /props was not granted")
	}
	if n := st.sched.Snapshot().Inflight; n != 1 {
		t.Fatalf("inflight %d: GET /props must hold a Lease", n)
	}
	b.Exit(1, "boom")
	schedtest.Eventually(t, 5*time.Second, func() bool { _, failed := st.sched.Snapshot().Failed["a"]; return failed })
	close(release)
	r := await(t, done, 5*time.Second)
	if e := decodeError(t, r.body); r.code != 502 || e["code"] != "upstream_error" || e["message"] != `llama-server for "a" exited` {
		t.Fatalf("%d: %v", r.code, e)
	}
	if len(seen) != 0 {
		t.Fatalf("stale request reached upstream: %s", <-seen)
	}
}

// H37 (§8.4 v3): GET /models и GET /v1/models при статусах loaded, loading, unloaded и failed для модели llama,
// модели Strata и варианта: у каждого элемента source == "preset", остальные поля не изменены.
func TestH37ModelsSourcePreset(t *testing.T) {
	names := []string{
		"ll-loaded", "ll-loading", "ll-unloaded", "ll-failed",
		"st-loaded", "st-loading", "st-unloaded", "st-failed",
	}
	cfg := schedtest.Config(names...)
	for i := range cfg.Models {
		id := cfg.Models[i].ID
		if strings.HasPrefix(id, "st-") {
			cfg.Models[i].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
			cfg.Models[i].Path = `C:\Strata\install\` + id + `.json`
			cfg.Models[i].ContextLength = 8192
		}
		cfg.Models[i].Variants = []config.Variant{{Name: "v", ID: id + "-v", Bias: []byte(`[[1,false]]`), Entries: 1}}
	}

	b := kindBackend{schedtest.New()}
	b.SetPlan("ll-failed", schedtest.Plan{Fail: true})
	b.SetPlan("st-failed", schedtest.Plan{Fail: true})
	llGate := make(chan struct{})
	stGate := make(chan struct{})
	var closeLL, closeST sync.Once
	t.Cleanup(func() {
		closeLL.Do(func() { close(llGate) })
		closeST.Do(func() { close(stGate) })
	})
	b.SetPlan("ll-loading", schedtest.Plan{Gate: llGate})
	b.SetPlan("st-loading", schedtest.Plan{Gate: stGate})

	st := newStack(t, cfg, b, b.Backend)

	for i, failID := range []string{"ll-failed", "st-failed"} {
		if err := st.sched.Load(failID); err != nil {
			t.Fatal(err)
		}
		wantFailed := i + 1
		schedtest.Eventually(t, 5*time.Second, func() bool {
			sn := st.sched.Snapshot()
			return sn.Phase == scheduler.PhaseEmpty && len(sn.Failed) == wantFailed
		})
	}

	assertCatalog := func(stage string, wantStatus map[string]string) {
		t.Helper()
		for _, endpoint := range []string{"/models", "/v1/models"} {
			v1 := endpoint == "/v1/models"
			body := getJSON(t, st, endpoint)
			if v1 && body["object"] != "list" {
				t.Fatalf("%s %s: top object=%v, want list", stage, endpoint, body["object"])
			}
			if !v1 && body["object"] != "" {
				t.Fatalf("%s %s: top object=%v, want empty string", stage, endpoint, body["object"])
			}
			its := items(body)
			if len(its) != len(names)*2 {
				t.Fatalf("%s %s: got %d items, want %d", stage, endpoint, len(its), len(names)*2)
			}
			for _, it := range its {
				id := fmt.Sprint(it["id"])
				if it["source"] != "preset" {
					t.Fatalf("%s %s item %q: source=%#v, want %q", stage, endpoint, id, it["source"], "preset")
				}
				if it["can_remove"] != false {
					t.Fatalf("%s %s item %q: can_remove=%v, want false", stage, endpoint, id, it["can_remove"])
				}
				wantCtxStr := "4096"
				if strings.HasPrefix(id, "st-") {
					wantCtxStr = "8192"
				}
				if args, ok := statusOf(it)["args"].([]any); !ok || !slices.Equal(args, []any{"--ctx-size", wantCtxStr}) {
					t.Fatalf("%s %s item %q: status.args=%v, want [--ctx-size %s]", stage, endpoint, id, statusOf(it)["args"], wantCtxStr)
				}
				if !v1 {
					if _, hasPath := it["path"]; hasPath {
						t.Fatalf("%s %s item %q: unexpected path field", stage, endpoint, id)
					}
				} else {
					wantCtx := float64(4096)
					if strings.HasPrefix(id, "st-") {
						wantCtx = 8192
					}
					if it["object"] != "model" || it["owned_by"] != "locallm" || it["context_length"] != wantCtx {
						t.Fatalf("%s %s item %q: object=%v owned_by=%v context_length=%v", stage, endpoint, id, it["object"], it["owned_by"], it["context_length"])
					}
				}
			}
			for base, want := range wantStatus {
				for _, id := range []string{base, base + "-v"} {
					it := itemByID(body, id)
					if it == nil {
						t.Fatalf("%s %s: missing item %q", stage, endpoint, id)
					}
					stMap := statusOf(it)
					if want == "failed" {
						if stMap["value"] != failedValue || stMap["failed"] != true {
							t.Fatalf("%s %s item %q: status=%v, want failed (%q, failed:true)", stage, endpoint, id, stMap, failedValue)
						}
					} else if stMap["value"] != want || stMap["failed"] != nil {
						t.Fatalf("%s %s item %q: status=%v, want %q", stage, endpoint, id, stMap, want)
					}
				}
			}
		}
	}

	// 1. llama loaded, llama/strata unloaded, llama/strata failed
	loadAndWait(t, st, "ll-loaded")
	assertCatalog("llama-loaded", map[string]string{
		"ll-loaded":   "loaded",
		"ll-unloaded": "unloaded",
		"ll-failed":   "failed",
		"st-unloaded": "unloaded",
		"st-failed":   "failed",
	})

	// 2. llama loading
	if err := st.sched.Load("ll-loading"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "ll-loading"
	})
	assertCatalog("llama-loading", map[string]string{
		"ll-loading":  "loading",
		"ll-unloaded": "unloaded",
		"ll-failed":   "failed",
		"st-unloaded": "unloaded",
		"st-failed":   "failed",
	})
	closeLL.Do(func() { close(llGate) })
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "ll-loading"
	})

	// 3. strata loaded
	loadAndWait(t, st, "st-loaded")
	assertCatalog("strata-loaded", map[string]string{
		"st-loaded":   "loaded",
		"ll-unloaded": "unloaded",
		"ll-failed":   "failed",
		"st-unloaded": "unloaded",
		"st-failed":   "failed",
	})

	// 4. strata loading
	if err := st.sched.Load("st-loading"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "st-loading"
	})
	assertCatalog("strata-loading", map[string]string{
		"st-loading":  "loading",
		"ll-unloaded": "unloaded",
		"ll-failed":   "failed",
		"st-unloaded": "unloaded",
		"st-failed":   "failed",
	})
	closeST.Do(func() { close(stGate) })
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "st-loading"
	})
}

// H38 (§8.4 v3): GET /props без model отвечает хост как router (200 {"role":"router","models_autoload":true})
// при пустом автомате, во время загрузки и при загруженной модели — без Lease и без обращения к процессу;
// на паузе — 503 host_paused; GET /props?model=a&autoload=false к загруженной a передаётся процессу модели.
func TestH38PropsWithoutModelRouter(t *testing.T) {
	seen := make(chan string, 4)
	gate := make(chan struct{})
	var closeGate sync.Once
	t.Cleanup(func() { closeGate.Do(func() { close(gate) }) })

	var grants int
	var grantsMu sync.Mutex
	b := schedtest.New()
	b.SetPlan("a", schedtest.Plan{Handler: propsHandler(seen)})
	b.SetPlan("b", schedtest.Plan{Gate: gate, Handler: propsHandler(seen)})
	st := newStack(t, schedtest.Config("a", "b"), b, b, withAfterGrant(func(*http.Request) {
		grantsMu.Lock()
		grants++
		grantsMu.Unlock()
	}))

	grantCount := func() int {
		grantsMu.Lock()
		defer grantsMu.Unlock()
		return grants
	}

	assertRouterProps := func(stage string, wantPhase scheduler.Phase, wantCurrent string) {
		t.Helper()
		before := st.sched.Snapshot()
		beforeGrants := grantCount()
		resp, body := st.authed(http.MethodGet, "/props", "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: status=%d content-type=%q body=%s", stage, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		if strings.TrimSpace(string(body)) != `{"role":"router","models_autoload":true}` {
			t.Fatalf("%s: body=%s, want router props JSON", stage, body)
		}
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("%s: decode JSON: %v", stage, err)
		}
		if len(got) != 2 || got["role"] != "router" || got["models_autoload"] != true {
			t.Fatalf("%s: got=%v, want {role:router models_autoload:true}", stage, got)
		}
		if len(seen) != 0 {
			t.Fatalf("%s: GET /props reached model upstream: %s", stage, <-seen)
		}
		if grantCount() != beforeGrants {
			t.Fatalf("%s: GET /props acquired a Lease (grants %d -> %d)", stage, beforeGrants, grantCount())
		}
		after := st.sched.Snapshot()
		if after.Phase != wantPhase || after.Current != wantCurrent ||
			after.Phase != before.Phase || after.Gen != before.Gen || after.Current != before.Current ||
			after.Target != before.Target || len(after.Queue) != len(before.Queue) || after.Inflight != 0 {
			t.Fatalf("%s: scheduler changed or unexpected: %+v -> %+v", stage, before, after)
		}
	}

	// 1. Пустой автомат
	assertRouterProps("empty", scheduler.PhaseEmpty, "")
	if s := b.Starts(); len(s) != 0 {
		t.Fatalf("empty starts=%v, want none", s)
	}

	// 2. Во время загрузки
	if err := st.sched.Load("b"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "b"
	})
	assertRouterProps("loading", scheduler.PhaseLoading, "b")
	closeGate.Do(func() { close(gate) })
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "b"
	})

	// 3. При загруженной модели
	loadAndWait(t, st, "a")
	assertRouterProps("loaded", scheduler.PhaseReady, "a")

	// 4. GET /props?model=a&autoload=false к загруженной a передаётся процессу модели
	beforeGrants := grantCount()
	resp, body := st.authed(http.MethodGet, "/props?model=a&autoload=false", "")
	if resp.StatusCode != http.StatusOK || string(body) != `{"chat_template":"tmpl"}` {
		t.Fatalf("GET /props?model=a&autoload=false: %d %s", resp.StatusCode, body)
	}
	if got, want := <-seen, `GET /props?model=a&autoload=false auth=""`; got != want {
		t.Fatalf("upstream saw %q, want %q", got, want)
	}
	if grantCount() != beforeGrants+1 {
		t.Fatalf("GET /props?model=a did not grant Lease: grants %d -> %d", beforeGrants, grantCount())
	}
	schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 })

	// 5. На паузе — 503 host_paused
	if err := st.sched.Pause(false); err != nil {
		t.Fatal(err)
	}
	beforeGrants = grantCount()
	resp, body = st.authed(http.MethodGet, "/props", "")
	e := wantError(t, resp, body, http.StatusServiceUnavailable, "host_paused", "server_error")
	if resp.Header.Get("x-should-retry") != "false" || e["message"] != pausedMessage {
		t.Fatalf("paused GET /props: x-should-retry=%q error=%v", resp.Header.Get("x-should-retry"), e)
	}
	if len(seen) != 0 {
		t.Fatalf("paused GET /props reached upstream: %s", <-seen)
	}
	if grantCount() != beforeGrants || st.sched.Snapshot().Inflight != 0 {
		t.Fatalf("paused GET /props changed grants or inflight")
	}
	if err := st.sched.Resume(); err != nil {
		t.Fatal(err)
	}
}

// H39 (§8.4 v3): GET /models и GET /v1/models: у qwen4 (контекст 262144) status.args — ["--ctx-size","262144"] при
// unloaded, loading, loaded и failed; у варианта — контекст его имени запуска; у профиля — контекст профиля;
// у модели без известного контекста — []; других аргументов в status.args нет.
func TestH39ModelsStatusArgsCtxSize(t *testing.T) {
	cfg := schedtest.Config("qwen4", "qwen4-128k", "llama-m", "llama-m-small", "noctx")
	strataRT := config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
	cfg.Models = []config.Model{
		{
			ID: "qwen4", Base: "qwen4", RT: strataRT,
			Path:          `C:\Strata\install\qwen4.json`,
			Args:          []string{"--max-context", "262144", "--kv", "int8", "--secret-arg"},
			ContextLength: 262144,
			Variants:      []config.Variant{{Name: "ru", ID: "qwen4-ru", Bias: []byte(`[[1,false]]`), Entries: 1}},
		},
		{
			ID: "qwen4-128k", Base: "qwen4", Profile: "128k", RT: strataRT,
			Path:          `C:\Strata\install\qwen4.json`,
			Args:          []string{"--max-context", "131072", "--secret-prof"},
			ContextLength: 131072,
			Variants:      []config.Variant{{Name: "ru", ID: "qwen4-128k-ru", Bias: []byte(`[[1,false]]`), Entries: 1}},
		},
		{
			ID: "llama-m", Base: "llama-m",
			Path:          `C:\models\llama-m.gguf`,
			Args:          []string{"-c", "16384", "--no-webui"},
			ContextLength: 16384,
			Variants:      []config.Variant{{Name: "v", ID: "llama-m-v", Bias: []byte(`[[2,false]]`), Entries: 1}},
		},
		{
			ID: "llama-m-small", Base: "llama-m", Profile: "small",
			Path:          `C:\models\llama-m.gguf`,
			Args:          []string{"-c", "8192", "--no-webui"},
			ContextLength: 8192,
			Variants:      []config.Variant{{Name: "v", ID: "llama-m-small-v", Bias: []byte(`[[2,false]]`), Entries: 1}},
		},
		{
			ID: "noctx", Base: "noctx",
			Path:          `C:\models\noctx.gguf`,
			Args:          []string{"--no-webui"},
			ContextLength: 0,
			Variants:      []config.Variant{{Name: "v", ID: "noctx-v", Bias: []byte(`[[3,false]]`), Entries: 1}},
		},
	}

	b := kindBackend{schedtest.New()}
	st := newStack(t, cfg, b, b.Backend)

	wantArgs := map[string][]any{
		"qwen4":           {"--ctx-size", "262144"},
		"qwen4-ru":        {"--ctx-size", "262144"},
		"qwen4-128k":      {"--ctx-size", "131072"},
		"qwen4-128k-ru":   {"--ctx-size", "131072"},
		"llama-m":         {"--ctx-size", "16384"},
		"llama-m-v":       {"--ctx-size", "16384"},
		"llama-m-small":   {"--ctx-size", "8192"},
		"llama-m-small-v": {"--ctx-size", "8192"},
		"noctx":           {},
		"noctx-v":         {},
	}
	wantCtx := map[string]int{
		"qwen4":           262144,
		"qwen4-ru":        262144,
		"qwen4-128k":      131072,
		"qwen4-128k-ru":   131072,
		"llama-m":         16384,
		"llama-m-v":       16384,
		"llama-m-small":   8192,
		"llama-m-small-v": 8192,
		"noctx":           0,
		"noctx-v":         0,
	}
	leakedArgs := []string{"--max-context", "--kv", "int8", "--secret-arg", "--secret-prof", "--no-webui"}

	assertCatalog := func(stage string, qwenStatus string) {
		t.Helper()
		for _, endpoint := range []string{"/models", "/v1/models"} {
			v1 := endpoint == "/v1/models"
			resp, rawBody := st.authed(http.MethodGet, endpoint, "")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s %s: status=%d body=%s", stage, endpoint, resp.StatusCode, rawBody)
			}
			for _, secret := range leakedArgs {
				if strings.Contains(string(rawBody), secret) {
					t.Fatalf("%s %s: response leaked argument %q", stage, endpoint, secret)
				}
			}
			var body map[string]any
			if err := json.Unmarshal(rawBody, &body); err != nil {
				t.Fatalf("%s %s: decode: %v", stage, endpoint, err)
			}
			its := items(body)
			if len(its) != len(wantArgs) {
				t.Fatalf("%s %s: got %d items, want %d", stage, endpoint, len(its), len(wantArgs))
			}
			for _, it := range its {
				id := fmt.Sprint(it["id"])
				want, ok := wantArgs[id]
				if !ok {
					t.Fatalf("%s %s: unexpected item %q", stage, endpoint, id)
				}
				stMap := statusOf(it)
				gotArgs, ok := stMap["args"].([]any)
				if !ok || !slices.Equal(gotArgs, want) {
					t.Fatalf("%s %s item %q: status.args=%#v, want %#v", stage, endpoint, id, stMap["args"], want)
				}
				if v1 {
					if c := wantCtx[id]; c > 0 {
						if it["context_length"] != float64(c) {
							t.Fatalf("%s %s item %q: context_length=%v, want %d", stage, endpoint, id, it["context_length"], c)
						}
					} else if _, exists := it["context_length"]; exists {
						t.Fatalf("%s %s item %q: unexpected context_length=%v", stage, endpoint, id, it["context_length"])
					}
				}
				if id == "qwen4" || id == "qwen4-ru" {
					switch qwenStatus {
					case "failed":
						if stMap["value"] != failedValue || stMap["failed"] != true {
							t.Fatalf("%s %s item %q: status=%v, want failed", stage, endpoint, id, stMap)
						}
					default:
						if stMap["value"] != qwenStatus || stMap["failed"] != nil {
							t.Fatalf("%s %s item %q: status=%v, want %q", stage, endpoint, id, stMap, qwenStatus)
						}
					}
				}
			}
		}
	}

	// 1. qwen4 unloaded (и все остальные модели/профили/варианты unloaded)
	assertCatalog("qwen4-unloaded", "unloaded")

	// 2. qwen4 loading
	gate := make(chan struct{})
	var closeGate sync.Once
	t.Cleanup(func() { closeGate.Do(func() { close(gate) }) })
	b.SetPlan("qwen4", schedtest.Plan{Gate: gate})
	if err := st.sched.Load("qwen4"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "qwen4"
	})
	assertCatalog("qwen4-loading", "loading")

	// 3. qwen4 loaded
	closeGate.Do(func() { close(gate) })
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "qwen4"
	})
	assertCatalog("qwen4-loaded", "loaded")

	// 4. Профиль qwen4-128k и модель без известного контекста noctx в статусе loaded
	loadAndWait(t, st, "qwen4-128k")
	assertCatalog("profile-loaded", "unloaded")

	loadAndWait(t, st, "noctx")
	assertCatalog("noctx-loaded", "unloaded")

	// 5. qwen4 failed
	b.SetPlan("qwen4", schedtest.Plan{Fail: true})
	if err := st.sched.Load("qwen4"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := st.sched.Snapshot()
		return sn.Phase == scheduler.PhaseEmpty && len(sn.Failed) == 1
	})
	assertCatalog("qwen4-failed", "failed")
}
