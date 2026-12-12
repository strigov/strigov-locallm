package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/fakeupstream"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

type spyHeaders struct {
	mu    sync.Mutex
	paths []string
}

func (s *spyHeaders) Ready(path string) (gguf.Info, bool) {
	s.mu.Lock()
	s.paths = append(s.paths, path)
	s.mu.Unlock()
	return gguf.Info{ContextTrain: 131072, EmbeddingLen: 4096}, true
}

func (s *spyHeaders) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths)
}

func readStrataRequests(t *testing.T, recPath string) []struct {
	Type   string `json:"type"`
	Seq    int    `json:"seq"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
} {
	t.Helper()
	data, err := os.ReadFile(recPath)
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		Type   string `json:"type"`
		Seq    int    `json:"seq"`
		Method string `json:"method"`
		Path   string `json:"path"`
		Query  string `json:"query"`
		Body   string `json:"body"`
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var r struct {
			Type   string `json:"type"`
			Seq    int    `json:"seq"`
			Method string `json:"method"`
			Path   string `json:"path"`
			Query  string `json:"query"`
			Body   string `json:"body"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Type == "request" && r.Method == http.MethodPost {
			out = append(out, r)
		}
	}
	return out
}

// AC15 для Strata (H26): тело в файле поддельного рантайма — один logit_bias со списком варианта, model — имя запуска,
// остальные значения байт в байт в прежнем порядке, Content-Length верный, запрос с именем запуска не изменён.
func TestH26VariantBodyStrata(t *testing.T) {
	t.Run("fakeupstream record file", func(t *testing.T) {
		h := testutil.NewHostDir(t, testutil.HostOptions{
			LlamaPort:   testutil.FreePort(t),
			NoServerExe: true,
		})
		dir := h.Dir
		sd := filepath.Join(dir, "strata")
		rec := filepath.Join(dir, "record.jsonl")
		t.Setenv(fakeupstream.RecordEnv, rec)
		rc := map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Qwen4-Actual",
			"args":       []string{"--max-context", "8192"},
		}
		testutil.FakeStrata(t, sd, testutil.WithFakeStrataExe(), testutil.WithFakeStrataRunConfig("qwen4.json", rc))
		biasPath := filepath.Join(sd, "russian", "soft.json")
		if err := os.MkdirAll(filepath.Dir(biasPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(biasPath, []byte("[ [101, false] , [202, -5.5] ]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.WriteModelsText(t, "version: 2\nruntimes:\n"+
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n"+
			"models:\n  qwen4:\n    runtime: st\n    path: '{dir}\\strata\\install\\qwen4.json'\n"+
			"    args: ['--max-context', '8192']\n"+
			"    variants:\n      ru-soft: {logit_bias_file: '{dir}\\strata\\russian\\soft.json'}\n")
		a := adminStackFor(t, h, realBackend(t))

		// 1. Запрос через вариант без logit_bias: добавляется в конец, model — имя запуска, остальные значения байт в байт.
		noBias := `{"temperature":0.700,"model":"qwen4-ru-soft","extra":{"arr":[1,true,"<tag>","é"]},"messages":[{"role":"user","content":"hi"}]}`
		resp, body := a.authed(http.MethodPost, "/v1/chat/completions", noBias)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("variant without bias: %d %s", resp.StatusCode, body)
		}

		// 2. Запрос через вариант с клиентским logit_bias, повтором ключа и экранированным ключом: все удалены, в конце — один список варианта.
		withBias := `{"logit_bias":[[99,100]],"model":"qwen4-ru-soft","logit\u005fbias":{"1":-10},"x":1e2,"Logit_Bias":[7],"logit_bias":[[88,5]]}`
		resp, body = a.authed(http.MethodPost, "/v1/chat/completions", withBias)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("variant with bias: %d %s", resp.StatusCode, body)
		}

		// 3. Запрос с именем запуска: тело не разбирается и доходит байт в байт (включая пробелы и клиентский logit_bias).
		launchRaw := "{\n  \"model\": \"qwen4\",\n  \"logit_bias\": [ [42, -10] ],\n  \"x\": 1.000\n}"
		resp, body = a.authed(http.MethodPost, "/v1/chat/completions", launchRaw)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("launch name: %d %s", resp.StatusCode, body)
		}

		reqs := readStrataRequests(t, rec)
		if len(reqs) != 3 {
			t.Fatalf("got %d POST requests, want 3: %+v", len(reqs), reqs)
		}
		want1 := `{"temperature":0.700,"model":"qwen4","extra":{"arr":[1,true,"<tag>","é"]},"messages":[{"role":"user","content":"hi"}],"logit_bias":[[101,false],[202,-5.5]]}`
		if reqs[0].Body != want1 {
			t.Fatalf("req 1 body:\ngot:  %s\nwant: %s", reqs[0].Body, want1)
		}
		want2 := `{"model":"qwen4","x":1e2,"Logit_Bias":[7],"logit_bias":[[101,false],[202,-5.5]]}`
		if reqs[1].Body != want2 {
			t.Fatalf("req 2 body:\ngot:  %s\nwant: %s", reqs[1].Body, want2)
		}
		if reqs[2].Body != launchRaw {
			t.Fatalf("req 3 (launch name) body modified:\ngot:  %q\nwant: %q", reqs[2].Body, launchRaw)
		}

		logs := a.logs.String()
		if !strings.Contains(logs, `model=qwen4-ru-soft`) || !strings.Contains(logs, `variant=ru-soft`) {
			t.Fatalf("access log missing model/variant:\n%s", logs)
		}
	})

	t.Run("Content-Length header and wire length", func(t *testing.T) {
		var mu sync.Mutex
		var gotBody []byte
		var gotCL int64
		var gotHdrCL string
		b := kindBackend{schedtest.New()}
		b.SetPlan("qwen4", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotBody, gotCL, gotHdrCL = raw, r.ContentLength, r.Header.Get("Content-Length")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		cfg := schedtest.Config("qwen4")
		cfg.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
		cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "qwen4-ru", Bias: []byte(`[[1,false]]`), Entries: 1}}
		st := newStack(t, cfg, b, b.Backend)

		sent := `{"a":1.500,"model":"qwen4-ru","logit_bias":[[9,9]],"b":"x"}`
		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", sent)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		want := `{"a":1.500,"model":"qwen4","b":"x","logit_bias":[[1,false]]}`
		mu.Lock()
		defer mu.Unlock()
		if string(gotBody) != want {
			t.Fatalf("upstream body:\ngot:  %s\nwant: %s", gotBody, want)
		}
		if gotCL != int64(len(want)) || gotHdrCL != strconv.Itoa(len(want)) {
			t.Fatalf("Content-Length mismatch: r.ContentLength=%d Header=%q, want %d", gotCL, gotHdrCL, len(want))
		}
	})

	t.Run("R7 case-insensitive modelOf and exact model rewrite", func(t *testing.T) {
		var mu sync.Mutex
		var gotBodies []string
		b := kindBackend{schedtest.New()}
		b.SetPlan("qwen4", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotBodies = append(gotBodies, string(raw))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		cfg := schedtest.Config("qwen4")
		cfg.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
		cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "qwen4-ru", Bias: []byte(`[[1,false]]`), Entries: 1}}
		st := newStack(t, cfg, b, b.Backend)

		// Имя запуска с ключом "Model" в другом регистре (без вариантов) проходит 200, как в v2/MVP.
		launchCap := `{"Model":"qwen4","messages":[]}`
		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", launchCap)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("capitalized Model for launch name: %d %s", resp.StatusCode, body)
		}

		// Экранированный ключ "\u006dodel" декодируется в точный "model" — и распознаётся, и переписывается на имя запуска.
		resp, body = st.authed(http.MethodPost, "/v1/chat/completions", `{"\u006dodel":"qwen4-ru","messages":[]}`)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("escaped model key: %d %s", resp.StatusCode, body)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(gotBodies) != 2 || gotBodies[0] != launchCap || gotBodies[1] != `{"\u006dodel":"qwen4","messages":[],"logit_bias":[[1,false]]}` {
			t.Fatalf("gotBodies=%q", gotBodies)
		}

		// И модель без вариантов с {"Model":"a"} проходит 200, как в v2/MVP.
		var plainGot string
		bp := schedtest.New()
		bp.SetPlan("a", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			plainGot = string(raw)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		stp := newStack(t, schedtest.Config("a"), bp, bp)
		plainCap := `{"Model":"a","messages":[]}`
		resp, body = stp.authed(http.MethodPost, "/v1/chat/completions", plainCap)
		if resp.StatusCode != http.StatusOK || plainGot != plainCap {
			t.Fatalf("plain capitalized Model: %d %s (got=%q)", resp.StatusCode, body, plainGot)
		}
	})
}

// AC15 для llama (итог S13): варианты разрешены; подстановка logit_bias в тело без замены поля model, остальные значения
// байт в байт, Content-Length верный; запрос с именем запуска и GET /props без изменений.
func TestH26LlamaVariantRule(t *testing.T) {
	t.Run("schedtest handler", func(t *testing.T) {
		var mu sync.Mutex
		var gotBody []byte
		var gotCL int64
		var gotQuery string
		b := kindBackend{schedtest.New()}
		b.SetPlan("l", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotBody, gotCL, gotQuery = raw, r.ContentLength, r.URL.RawQuery
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		cfg := schedtest.Config("l")
		cfg.Models[0].RT = config.LlamaRuntimeSpec(`C:\llama\llama-server.exe`, nil)
		cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "l-ru", Bias: []byte(`[[11751,false],[57590,-100]]`), Entries: 2}}
		st := newStack(t, cfg, b, b.Backend)

		sent := `{"temperature":0.50,"model":"l-ru","logit_bias":[[1,2]],"messages":[{"role":"user","content":"Paris"}]}`
		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", sent)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		want := `{"temperature":0.50,"model":"l-ru","messages":[{"role":"user","content":"Paris"}],"logit_bias":[[11751,false],[57590,-100]]}`
		mu.Lock()
		if string(gotBody) != want || gotCL != int64(len(want)) {
			mu.Unlock()
			t.Fatalf("llama variant body=%s (cl=%d), want=%s (cl=%d)", gotBody, gotCL, want, len(want))
		}
		mu.Unlock()

		// Запрос с именем запуска не разбирается и не меняется.
		launchRaw := "{ \"model\": \"l\",\n  \"logit_bias\": [[3, 4]] }"
		resp, body = st.authed(http.MethodPost, "/v1/chat/completions", launchRaw)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		mu.Lock()
		if string(gotBody) != launchRaw || gotCL != int64(len(launchRaw)) {
			mu.Unlock()
			t.Fatalf("llama launch body modified: %q vs %q", gotBody, launchRaw)
		}
		mu.Unlock()

		// GET /props для llama: строка запроса передаётся без изменений.
		resp, body = st.authed(http.MethodGet, "/props?model=l-ru&autoload=false", "")
		if resp.StatusCode != 200 {
			t.Fatalf("/props: %d %s", resp.StatusCode, body)
		}
		mu.Lock()
		if gotQuery != "model=l-ru&autoload=false" {
			mu.Unlock()
			t.Fatalf("llama /props query=%q, want model=l-ru&autoload=false", gotQuery)
		}
		mu.Unlock()
	})

	t.Run("fakeupstream real supervisor", func(t *testing.T) {
		dir := t.TempDir()
		rec := filepath.Join(dir, "record.jsonl")
		reqLog := filepath.Join(dir, "requests.jsonl")
		t.Setenv(fakeupstream.RecordEnv, rec)
		t.Setenv(fakeupstream.RequestsEnv, reqLog)

		st, _ := newRealStack(t, nil, func(cfg *config.Config) {
			cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "a-ru", Bias: []byte(`[[11751,false],[57590,-100]]`), Entries: 2}}
		})

		sentVar := `{"temperature":0.50,"model":"a-ru","logit_bias":[[1,2]],"messages":[{"role":"user","content":"Paris"}]}`
		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", sentVar)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("variant chat: %d %s", resp.StatusCode, body)
		}
		sentLaunch := "{\n  \"model\": \"a\",\n  \"logit_bias\": [[3, 4]]\n}"
		resp, body = st.authed(http.MethodPost, "/v1/chat/completions", sentLaunch)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("launch chat: %d %s", resp.StatusCode, body)
		}

		recData, err := os.ReadFile(rec)
		if err != nil || !strings.Contains(string(recData), `"exe":`) {
			t.Fatalf("RecordEnv missing startup record (%v): %s", err, recData)
		}
		reqData, err := os.ReadFile(reqLog)
		if err != nil {
			t.Fatal(err)
		}
		var reqs []struct {
			Path          string `json:"path"`
			ContentLength int64  `json:"content_length"`
			Body          string `json:"body"`
		}
		for _, line := range strings.Split(strings.TrimSpace(string(reqData)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var r struct {
				Path          string `json:"path"`
				ContentLength int64  `json:"content_length"`
				Body          string `json:"body"`
			}
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, r)
		}
		wantVar := `{"temperature":0.50,"model":"a-ru","messages":[{"role":"user","content":"Paris"}],"logit_bias":[[11751,false],[57590,-100]]}`
		if len(reqs) != 2 || reqs[0].Body != wantVar || reqs[0].ContentLength != int64(len(wantVar)) ||
			reqs[1].Body != sentLaunch || reqs[1].ContentLength != int64(len(sentLaunch)) {
			t.Fatalf("fakeupstream llama RequestsEnv=%+v\nwant [0]=%s [1]=%s", reqs, wantVar, sentLaunch)
		}
	})
}

// H28: /v1/models и /models — варианты отдельными элементами со статусом имени запуска (только у имён Snapshot.Catalog,
// из live), в том числе после сохранения из панели по правилам TestPutKeepsNeighbourVariants; удаление варианта при
// загруженной модели — 200.
func TestH28VariantsInLists(t *testing.T) {
	o, vs := variantsOptions(t)
	b := schedtest.New()
	gate := make(chan struct{})
	b.SetPlan("b", schedtest.Plan{Fail: true})
	a := newAdminStack(t, o, fakeBackend(b))

	checkIDsAndStatuses := func(wantIDs []string, wantStatusA string) {
		t.Helper()
		for _, path := range []string{"/models", "/v1/models"} {
			body := getJSON(t, a.stack, path)
			its := items(body)
			var ids []string
			for _, it := range its {
				ids = append(ids, fmt.Sprint(it["id"]))
			}
			if !slices.Equal(ids, wantIDs) {
				t.Fatalf("GET %s: ids %v, want %v", path, ids, wantIDs)
			}
			baseA := itemByID(body, "a")
			for _, id := range []string{"a", "a-ru-soft", "a-ru"} {
				if !slices.Contains(wantIDs, id) {
					continue
				}
				it := itemByID(body, id)
				if st := statusOf(it); st["value"] != wantStatusA {
					t.Fatalf("GET %s: %s status %v, want %s", path, id, st, wantStatusA)
				}
				if !reflect.DeepEqual(it["architecture"], baseA["architecture"]) ||
					!reflect.DeepEqual(it["meta"], baseA["meta"]) ||
					it["path"] != baseA["path"] || it["context_length"] != baseA["context_length"] {
					t.Fatalf("GET %s: variant %s differs from launch a:\ngot:  %v\nwant: %v", path, id, it, baseA)
				}
			}
		}
	}

	checkIDsAndStatuses([]string{"a", "a-ru-soft", "a-ru", "b"}, "unloaded")

	// Статус failed переносится на варианты? Проверим b в failed и a в loading/loaded.
	if err := a.sched.Load("b"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := a.sched.Snapshot()
		return sn.Phase == scheduler.PhaseEmpty && len(sn.Failed) == 1
	})
	if st := statusOf(itemByID(getJSON(t, a.stack, "/v1/models"), "b")); st["value"] != failedValue || st["failed"] != true {
		t.Fatalf("b failed status: %v", st)
	}

	b.SetPlan("a", schedtest.Plan{Gate: gate})
	if err := a.sched.Load("a"); err != nil {
		t.Fatal(err)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := a.sched.Snapshot()
		return sn.Phase == scheduler.PhaseLoading && sn.Current == "a"
	})
	checkIDsAndStatuses([]string{"a", "a-ru-soft", "a-ru", "b"}, "loading")
	close(gate)
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := a.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "a"
	})
	checkIDsAndStatuses([]string{"a", "a-ru-soft", "a-ru", "b"}, "loaded")

	// Сохранение из панели по правилам docFromViewGo (правка соседней модели b): варианты a остаются в /models и /v1/models.
	view, resp := a.adminJSON(http.MethodGet, "/api/admin/models", "", http.StatusOK)
	doc := docFromViewGo(t, view)
	doc[1]["args"] = []any{"-c", "4096"}
	putBody, _ := json.Marshal(map[string]any{"models": doc})
	r, raw := a.put(resp.Header.Get("ETag"), string(putBody))
	wantJSON(t, r, raw, http.StatusOK)
	checkIDsAndStatuses([]string{"a", "a-ru-soft", "a-ru", "b"}, "loaded")

	// Удаление варианта a-ru при загруженной a: 200, restart_required пуст, a остаётся загруженной, a-ru уходит из списков.
	doc[0]["variants"] = []any{map[string]any{"name": "ru-soft", "logit_bias_file": vs[0].LogitBiasFile}}
	putBody, _ = json.Marshal(map[string]any{"models": doc})
	r, raw = a.put(a.etag(), string(putBody))
	saved := wantJSON(t, r, raw, http.StatusOK)
	if !reflect.DeepEqual(saved["restart_required"], []any{}) {
		t.Fatalf("deleting variant triggered restart_required: %v", saved)
	}
	checkIDsAndStatuses([]string{"a", "a-ru-soft", "b"}, "loaded")

	// Модель, которой нет в Snapshot.Catalog, но есть в live, не появляется в списках (вместе со своими вариантами).
	cur := a.live.Load()
	extra := *cur
	extra.Models = append(slices.Clone(cur.Models), config.Model{
		ID:       "x",
		Variants: []config.Variant{{Name: "ru", ID: "x-ru"}},
	})
	a.live.Store(&extra)
	checkIDsAndStatuses([]string{"a", "a-ru-soft", "b"}, "loaded")
}

// H29: модель Strata в /models и /v1/models — context_length и meta.n_ctx из --max-context, n_ctx_train и n_embd — 0,
// заголовок GGUF не читается, input_modalities по m.Vision.
func TestH29StrataMeta(t *testing.T) {
	spy := &spyHeaders{}
	cfg := schedtest.Config("sv", "st")
	cfg.Models[0].RT = config.RuntimeSpec{ID: "s", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
	cfg.Models[0].Path = `C:\Strata\install\sv.json`
	cfg.Models[0].ContextLength = 32768
	cfg.Models[0].Vision = true
	cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "sv-ru", Bias: []byte(`[[1,false]]`), Entries: 1}}

	cfg.Models[1].RT = config.RuntimeSpec{ID: "s", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
	cfg.Models[1].Path = `C:\Strata\install\st.json`
	cfg.Models[1].ContextLength = 16384
	cfg.Models[1].Vision = false

	b := kindBackend{schedtest.New()}
	st := newStack(t, cfg, b, b.Backend, func(s *server) { WithHeaders(spy)(s) })
	loadAndWait(t, st, "sv")

	v1 := getJSON(t, st, "/v1/models")
	ms := getJSON(t, st, "/models")

	for _, id := range []string{"sv", "sv-ru"} {
		it1 := itemByID(v1, id)
		if it1["context_length"] != float64(32768) {
			t.Fatalf("/v1/models %s context_length=%v, want 32768", id, it1["context_length"])
		}
		for name, body := range map[string]map[string]any{"/v1/models": v1, "/models": ms} {
			it := itemByID(body, id)
			meta, ok := it["meta"].(map[string]any)
			if !ok || meta["n_ctx"] != float64(32768) || meta["n_ctx_train"] != float64(0) || meta["n_embd"] != float64(0) {
				t.Fatalf("%s %s meta=%v, want n_ctx=32768, n_ctx_train=0, n_embd=0", name, id, it["meta"])
			}
			arch, _ := it["architecture"].(map[string]any)
			if !reflect.DeepEqual(arch["input_modalities"], []any{"text", "image"}) {
				t.Fatalf("%s %s input_modalities=%v, want [text image]", name, id, arch["input_modalities"])
			}
		}
	}
	stItem := itemByID(v1, "st")
	if stItem["context_length"] != float64(16384) {
		t.Fatalf("/v1/models st context_length=%v, want 16384", stItem["context_length"])
	}
	if arch, _ := stItem["architecture"].(map[string]any); !reflect.DeepEqual(arch["input_modalities"], []any{"text"}) {
		t.Fatalf("/v1/models st input_modalities=%v, want [text]", arch["input_modalities"])
	}
	if got := spy.seen(); len(got) != 0 {
		t.Fatalf("GGUF HeaderCache was queried for Strata models: %q", got)
	}
}

// §8.3, §10.7: проверка после Lease — вариант пропал (404 model_not_found), Bias == nil (503 variant_unavailable, Lease
// отпущен, рантайм ничего не получает), имя запуска идёт дальше и при RT.Available == false.
func TestVariantUnavailableAfterLease(t *testing.T) {
	t.Run("Bias == nil returns 503 and releases Lease; launch name still passes", func(t *testing.T) {
		var calls atomic.Int32
		b := kindBackend{schedtest.New()}
		b.SetPlan("t", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		cfg := schedtest.Config("t")
		cfg.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
		cfg.Models[0].Variants = []config.Variant{{Name: "a", ID: "t-a", Bias: []byte(`[[1,false]]`), Entries: 1}}
		st := newStack(t, cfg, b, b.Backend)
		loadAndWait(t, st, "t")

		// Имитация «Применить файл», заставшего рантайм недоступным: RT.Available=false, Bias=nil.
		unavailable := schedtest.Config("t")
		unavailable.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: false, Problem: "folder does not exist"}
		unavailable.Models[0].Variants = []config.Variant{{Name: "a", ID: "t-a", Bias: nil, Entries: 0}}
		st.live.Store(unavailable)

		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", `{"model":"t-a","messages":[]}`)
		e := wantError(t, resp, body, http.StatusServiceUnavailable, "variant_unavailable", "server_error")
		wantMsg := `variant "t-a" has no bias list: runtime "st" was not available when the models were applied; apply the models file again`
		if e["message"] != wantMsg {
			t.Fatalf("message=%v, want %q", e["message"], wantMsg)
		}
		if calls.Load() != 0 {
			t.Fatalf("upstream received %d requests, want 0", calls.Load())
		}
		schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 })

		// Имя запуска идёт дальше даже при RT.Available == false.
		resp, body = st.authed(http.MethodPost, "/v1/chat/completions", `{"model":"t","messages":[]}`)
		if resp.StatusCode != http.StatusOK || calls.Load() != 1 {
			t.Fatalf("launch name with RT.Available=false: %d %s (calls=%d)", resp.StatusCode, body, calls.Load())
		}
		schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 })
	})

	t.Run("variant removed after Lease returns 404 and releases Lease", func(t *testing.T) {
		var calls atomic.Int32
		b := kindBackend{schedtest.New()}
		b.SetPlan("t", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		cfg := schedtest.Config("t")
		cfg.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
		cfg.Models[0].Variants = []config.Variant{{Name: "a", ID: "t-a", Bias: []byte(`[[1,false]]`), Entries: 1}}

		var st *stack
		var afterGrantCalled atomic.Bool
		st = newStack(t, cfg, b, b.Backend, withAfterGrant(func(*http.Request) {
			afterGrantCalled.Store(true)
			st.live.Store(schedtest.Config("t")) // вариант удалён из live после выдачи Lease
		}))
		loadAndWait(t, st, "t")

		resp, body := st.authed(http.MethodPost, "/v1/chat/completions", `{"model":"t-a","messages":[]}`)
		wantError(t, resp, body, http.StatusNotFound, "model_not_found", "invalid_request_error")
		if !afterGrantCalled.Load() {
			t.Fatal("afterGrant hook was not called (rejected before Lease)")
		}
		if calls.Load() != 0 {
			t.Fatalf("upstream received %d requests, want 0", calls.Load())
		}
		schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 })
	})
}

// Разрешение имени варианта во всех маршрутах (§8.3), строка access (§14) и /api/admin/state (§10.6).
func TestNameResolutionAndStateF7(t *testing.T) {
	o, _ := variantsOptions(t)
	b := kindBackend{schedtest.New()}
	a := newAdminStack(t, o, fakeBackend(b.Backend))

	// /api/admin/state: runtimes в корне, у моделей runtime, kind, launch, variant; варианты отдельными элементами.
	st, _ := a.adminJSON(http.MethodGet, "/api/admin/state", "", http.StatusOK)
	rts, ok := st["runtimes"].([]any)
	if !ok || len(rts) != 1 {
		t.Fatalf("state runtimes=%v", st["runtimes"])
	}
	if rt0 := rts[0].(map[string]any); rt0["id"] != "llama" || rt0["kind"] != "llama" || rt0["available"] != true {
		t.Fatalf("state runtime[0]=%v", rt0)
	}
	ms := st["models"].([]any)
	if len(ms) != 4 {
		t.Fatalf("state models len=%d, want 4: %v", len(ms), ms)
	}
	checkStateItem := func(idx int, id, launch, variant, rt, kind string) {
		t.Helper()
		m := ms[idx].(map[string]any)
		if m["id"] != id || m["launch"] != launch || m["variant"] != variant || m["runtime"] != rt || m["kind"] != kind {
			t.Fatalf("state model[%d]=%v, want id=%s launch=%s variant=%s rt=%s kind=%s", idx, m, id, launch, variant, rt, kind)
		}
	}
	checkStateItem(0, "a", "a", "", "llama", "llama")
	checkStateItem(1, "a-ru-soft", "a", "ru-soft", "llama", "llama")
	checkStateItem(2, "a-ru", "a", "ru", "llama", "llama")
	checkStateItem(3, "b", "b", "", "llama", "llama")

	// /models/load и /models/unload по имени варианта.
	resp, body := a.authed(http.MethodPost, "/models/load", `{"model":"a-ru-soft"}`)
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"success":true}` {
		t.Fatalf("/models/load variant: %d %s", resp.StatusCode, body)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		sn := a.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "a"
	})
	resp, body = a.authed(http.MethodPost, "/models/unload", `{"model":"a-ru"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("/models/unload variant: %d %s", resp.StatusCode, body)
	}
	schedtest.Eventually(t, 5*time.Second, func() bool {
		return a.sched.Snapshot().Phase == scheduler.PhaseEmpty
	})

	// /api/swap по имени варианта.
	resp, body = a.authed(http.MethodPost, "/api/swap", `{"model":"a-ru-soft"}`)
	if v := wantJSON(t, resp, body, http.StatusOK); v["model"] != "a" {
		t.Fatalf("/api/swap variant: %v", v)
	}

	// /api/logs и /api/admin/logs по имени варианта.
	b.AppendLog("a", "line1")
	resp, body = a.authed(http.MethodGet, "/api/logs?model=a-ru-soft", "")
	if resp.StatusCode != 200 || !strings.HasSuffix(string(body), "line1\n") {
		t.Fatalf("/api/logs variant: %d %q", resp.StatusCode, body)
	}
	resp, body = a.admin(http.MethodGet, "/api/admin/logs?model=a-ru", "", testAdminKey)
	if resp.StatusCode != 200 || !strings.HasSuffix(string(body), "line1\n") {
		t.Fatalf("/api/admin/logs variant: %d %q", resp.StatusCode, body)
	}

	// /api/admin/load, /api/admin/restart, /api/admin/unload по имени варианта.
	for _, ep := range []string{"/api/admin/restart", "/api/admin/unload", "/api/admin/load"} {
		resp, body = a.admin(http.MethodPost, ep, `{"model":"a-ru-soft"}`, testAdminKey)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s variant: %d %s", ep, resp.StatusCode, body)
		}
		if ep == "/api/admin/unload" {
			schedtest.Eventually(t, 5*time.Second, func() bool { return a.sched.Snapshot().Phase == scheduler.PhaseEmpty })
		} else {
			schedtest.Eventually(t, 5*time.Second, func() bool {
				sn := a.sched.Snapshot()
				return sn.Phase == scheduler.PhaseReady && sn.Current == "a"
			})
		}
	}

	// Строка доступа: model из запроса и variant.
	logs := a.logs.String()
	for _, want := range []string{`path=/api/swap`, `model=a-ru-soft variant=ru-soft`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("access log missing %q:\n%s", want, logs)
		}
	}
	var hasLoadLine bool
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "msg=access") && strings.Contains(line, "path=/models/load") &&
			strings.Contains(line, "model=a-ru-soft") && strings.Contains(line, "variant=ru-soft") {
			hasLoadLine = true
		}
	}
	if !hasLoadLine {
		t.Fatalf("access log missing variant on /models/load:\n%s", logs)
	}

	// Вариант модели Strata: маршруты F5 не обходятся, /props заменяет только model с сохранением порядка,
	// /api/admin/logs отдает X-Locallm-Engine-Log.
	t.Run("strata variant routes props engine log", func(t *testing.T) {
		var mu sync.Mutex
		var seenProps []string
		var v1Calls atomic.Int32
		sb := kindBackend{schedtest.New()}
		sb.SetPlan("s", schedtest.Plan{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/props" {
				mu.Lock()
				seenProps = append(seenProps, r.URL.RawQuery)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"total_slots":1}`))
				return
			}
			v1Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})})
		h := testutil.NewHostDir(t, testutil.HostOptions{NoServerExe: true})
		sd := filepath.Join(h.Dir, "strata")
		testutil.FakeStrata(t, sd)
		rc := testutil.RunConfig(t, filepath.Join(sd, "install", "s.json"), []string{"--max-context", "8192"}, false)
		bf := biasFile(t, filepath.Join(sd, "ru.json"))
		h.WriteModelsText(t, "version: 2\nruntimes:\n  st:\n    kind: strata\n    dir: '"+sd+"'\nmodels:\n  s:\n    runtime: st\n    path: '"+rc+"'\n    args: ['--max-context', '8192']\n    variants:\n      ru: {logit_bias_file: '"+bf+"'}\n")
		sa := adminStackFor(t, h, func(*config.Config) (scheduler.Backend, LogSource) { return sb, sb.Backend })

		for _, forbidden := range []string{"/v1/load", "/v1/unload", "/v1/vram", "/v1/images/generations"} {
			resp, body := sa.authed(http.MethodPost, forbidden, `{"model":"s-ru"}`)
			wantError(t, resp, body, http.StatusNotFound, "not_found", "invalid_request_error")
		}
		if len(sb.Starts()) != 0 {
			t.Fatalf("forbidden route on variant started model: %v", sb.Starts())
		}

		resp, body := sa.authed(http.MethodPost, "/api/swap", `{"model":"s-ru"}`)
		wantJSON(t, resp, body, http.StatusOK)

		for _, q := range []string{"/props?model=s-ru&autoload=false", "/props?autoload=false&model=s-ru"} {
			resp, body = sa.authed(http.MethodGet, q, "")
			if resp.StatusCode != 200 {
				t.Fatalf("GET %s: %d %s", q, resp.StatusCode, body)
			}
		}
		mu.Lock()
		gotProps := slices.Clone(seenProps)
		mu.Unlock()
		wantProps := []string{"model=s&autoload=false", "autoload=false&model=s"}
		if !slices.Equal(gotProps, wantProps) {
			t.Fatalf("strata /props queries=%v, want %v", gotProps, wantProps)
		}

		resp, _ = sa.admin(http.MethodGet, "/api/admin/logs?model=s-ru", "", testAdminKey)
		if hdr := resp.Header.Get("X-Locallm-Engine-Log"); resp.StatusCode != 200 || hdr == "" {
			t.Fatalf("/api/admin/logs?model=s-ru: %d engine_log=%q", resp.StatusCode, hdr)
		}
		if v1Calls.Load() != 0 {
			t.Fatalf("forbidden route reached upstream (%d calls)", v1Calls.Load())
		}
	})
}

// Q3 (AC30): незакреплённая модель Strata — изменение run-конфига → загрузка → «Применить файл» →
// /v1/models, /models и /api/admin/state отдают новый контекст и модальности, PID процесса прежний.
func TestModelsMetaAfterApplyFile(t *testing.T) {
	h := testutil.NewHostDir(t, testutil.HostOptions{
		LlamaPort:   testutil.FreePort(t),
		NoServerExe: true,
	})
	dir := h.Dir
	sd := filepath.Join(dir, "strata")
	rcPath := filepath.Join(sd, "install", "q.json")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("q.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Q-Unpinned",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	biasPath := biasFile(t, filepath.Join(sd, "russian", "ru.json"))
	h.WriteModelsText(t, "version: 2\nruntimes:\n"+
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n"+
		"models:\n  q:\n    runtime: st\n    path: '{dir}\\strata\\install\\q.json'\n"+
		"    variants:\n      ru: {logit_bias_file: '"+biasPath+"'}\n")
	a := adminStackFor(t, h, realBackend(t))

	// До загрузки: значения из начального run-конфига.
	v1Before := getJSON(t, a.stack, "/v1/models")
	if it := itemByID(v1Before, "q"); it["context_length"] != float64(8192) {
		t.Fatalf("initial /v1/models context_length=%v, want 8192", it["context_length"])
	}

	// 1. Изменение run-конфига на диске (контекст 8192 -> 32768 и добавление vision).
	updatedRC, err := json.MarshalIndent(map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\tok`,
		"model_name": "Q-Unpinned",
		"args":       []string{"--max-context", "32768"},
		"vision":     map[string]any{"gpu": false},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rcPath, updatedRC, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Загрузка модели: Prepare перечитывает обновлённый run-конфиг.
	resp, body := a.authed(http.MethodPost, "/models/load", `{"model":"q"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/models/load: %d %s", resp.StatusCode, body)
	}
	schedtest.Eventually(t, 20*time.Second, func() bool {
		sn := a.sched.Snapshot()
		return sn.Phase == scheduler.PhaseReady && sn.Current == "q"
	})
	pidBefore := a.sched.Snapshot().PID
	if pidBefore == 0 {
		t.Fatal("expected non-zero PID after load")
	}

	// 3. «Применить файл» (ETag models.yaml прежний): PID не меняется, /v1/models и /models отдают 32768 и ["text","image"].
	a.adminJSON(http.MethodPost, "/api/admin/models/reload", `{}`, http.StatusOK)
	if gotPID := a.sched.Snapshot().PID; gotPID != pidBefore {
		t.Fatalf("PID changed after reload: %d -> %d", pidBefore, gotPID)
	}
	if a.sched.Snapshot().RestartRequired() {
		t.Fatal("unexpected restart_required after reload")
	}

	v1 := getJSON(t, a.stack, "/v1/models")
	ms := getJSON(t, a.stack, "/models")
	for _, id := range []string{"q", "q-ru"} {
		it1 := itemByID(v1, id)
		if it1["context_length"] != float64(32768) {
			t.Fatalf("/v1/models %s context_length=%v, want 32768", id, it1["context_length"])
		}
		for name, doc := range map[string]map[string]any{"/v1/models": v1, "/models": ms} {
			it := itemByID(doc, id)
			meta, _ := it["meta"].(map[string]any)
			if meta["n_ctx"] != float64(32768) {
				t.Fatalf("%s %s meta.n_ctx=%v, want 32768", name, id, meta["n_ctx"])
			}
			arch, _ := it["architecture"].(map[string]any)
			if !reflect.DeepEqual(arch["input_modalities"], []any{"text", "image"}) {
				t.Fatalf("%s %s input_modalities=%v, want [text image]", name, id, arch["input_modalities"])
			}
		}
	}
	stData, _ := a.adminJSON(http.MethodGet, "/api/admin/state", "", http.StatusOK)
	if stData["pid"] != float64(pidBefore) || stData["restart_required"] != false {
		t.Fatalf("state pid=%v restart_required=%v, want pid=%d false", stData["pid"], stData["restart_required"], pidBefore)
	}
	for _, m := range stData["models"].([]any) {
		row := m.(map[string]any)
		if row["context_length"] != float64(32768) {
			t.Fatalf("state model %v context_length=%v, want 32768", row["id"], row["context_length"])
		}
	}
}
