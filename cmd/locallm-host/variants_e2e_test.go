package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/fakeupstream"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

func writeBiasJSON(t *testing.T, p, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type strataReqRec struct {
	Type   string `json:"type"`
	Seq    int    `json:"seq"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
}

func readStrataRequestLines(t *testing.T, recPath string) []strataReqRec {
	t.Helper()
	data, err := os.ReadFile(recPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	end := strings.LastIndexByte(text, '\n')
	if end < 0 {
		return nil
	}
	var out []strataReqRec
	for _, line := range strings.Split(text[:end], "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var r strataReqRec
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Type == "request" {
			out = append(out, r)
		}
	}
	return out
}

// H25, AC30, AC19: разрешение имён вариантов, GET /props?model=qwen4-ru-soft&autoload=false (подмена query на qwen4,
// total_slots: 1), модель qwen3.8-flash-next-iq3 передана псевдонимом (POST и /props 200, ответ с этим именем),
// модель llama без изменений.
func TestE2EStrataPropsAndAlias(t *testing.T) {
	dir := t.TempDir()
	fakeLlama(t, filepath.Join(dir, "llama"))
	sd := filepath.Join(dir, "strata")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("qwen4.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Qwen4-Actual",
			"args":       []string{"--max-context", "8192"},
		}),
		testutil.WithFakeStrataRunConfig("qwen38.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Qwen3.8-Different",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	softBias := writeBiasJSON(t, filepath.Join(sd, "russian", "soft.json"), `[[1,false],[2,-5]]`)
	ruBias := writeBiasJSON(t, filepath.Join(sd, "russian", "ru.json"), `[[3,false]]`)
	llamaBias := writeBiasJSON(t, filepath.Join(dir, "models", "llama-ru.json"), `[[4,false]]`)

	rec := filepath.Join(dir, "record.jsonl")
	h := &strataHost{rec: rec, port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{
		Dir:         dir,
		Port:        h.port,
		NoServerExe: true,
		ModelsText: "version: 2\nruntimes:\n" +
			"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n" +
			"  l:\n    runtime: llama\n    path: '{models}\\a.gguf'\n" +
			"    variants:\n      ru: {logit_bias_file: '" + llamaBias + "'}\n" +
			"  qwen4:\n    runtime: st\n    path: '{dir}\\strata\\install\\qwen4.json'\n" +
			"    args: ['--max-context', '8192']\n" +
			"    variants:\n      ru-soft: {logit_bias_file: '" + softBias + "'}\n" +
			"  qwen3.8-flash-next-iq3:\n    runtime: st\n    path: '{dir}\\strata\\install\\qwen38.json'\n" +
			"    args: ['--max-context', '8192']\n" +
			"    variants:\n      ru: {logit_bias_file: '" + ruBias + "'}\n",
	}, fakeupstream.RecordEnv+"="+rec)

	// 1. Загрузка qwen4 через вариант (/models/load), GET /props с вариантом и с именем запуска.
	resp, body, err := h.call(http.MethodPost, "/models/load", `{"model":"qwen4-ru-soft"}`, h.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/models/load qwen4-ru-soft: %v %v %s", err, resp, body)
	}
	h.swap(t, "qwen4")

	for _, q := range []string{"/props?model=qwen4-ru-soft&autoload=false", "/props?model=qwen4&autoload=false"} {
		resp, body, err = h.call(http.MethodGet, q, "", h.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %v %v %s", q, err, resp, body)
		}
		var pr map[string]any
		if err := json.Unmarshal(body, &pr); err != nil || pr["total_slots"] != float64(1) {
			t.Fatalf("GET %s: %s (want total_slots: 1)", q, body)
		}
	}

	// /api/admin/logs?model=qwen4-ru-soft отдаёт X-Locallm-Engine-Log для имени запуска qwen4.
	resp, _ = h.admin(t, http.MethodGet, "/api/admin/logs?model=qwen4-ru-soft", "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Locallm-Engine-Log") == "" {
		t.Fatalf("/api/admin/logs?model=qwen4-ru-soft: %d engine_log=%q", resp.StatusCode, resp.Header.Get("X-Locallm-Engine-Log"))
	}

	// 2. Модель с именем хоста qwen3.8-flash-next-iq3 (псевдоним для Strata): генерация и /props — 200, ответ несёт это имя.
	h.swap(t, "qwen3.8-flash-next-iq3")
	for _, reqModel := range []string{"qwen3.8-flash-next-iq3", "qwen3.8-flash-next-iq3-ru"} {
		resp, body, err = h.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"`+reqModel+`","messages":[{"role":"user","content":"hi"}]}`, h.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("chat %s: %v %v %s", reqModel, err, resp, body)
		}
		var chat map[string]any
		if err := json.Unmarshal(body, &chat); err != nil || chat["model"] != "qwen3.8-flash-next-iq3" {
			t.Fatalf("chat %s response model=%v, body=%s", reqModel, chat["model"], body)
		}
	}
	for _, q := range []string{"/props?model=qwen3.8-flash-next-iq3&autoload=false", "/props?model=qwen3.8-flash-next-iq3-ru&autoload=false"} {
		resp, body, err = h.call(http.MethodGet, q, "", h.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %v %v %s", q, err, resp, body)
		}
		var pr map[string]any
		if err := json.Unmarshal(body, &pr); err != nil || pr["total_slots"] != float64(1) {
			t.Fatalf("GET %s: %s (want total_slots: 1)", q, body)
		}
	}

	// Проверяем запросы, дошедшие до поддельной Strata.
	reqs := readStrataRequestLines(t, rec)
	var propsQueries []string
	for _, r := range reqs {
		if r.Method == http.MethodGet && r.Path == "/props" {
			propsQueries = append(propsQueries, r.Query)
		}
	}
	wantQueries := []string{
		"model=qwen4&autoload=false",
		"model=qwen4&autoload=false",
		"model=qwen3.8-flash-next-iq3&autoload=false",
		"model=qwen3.8-flash-next-iq3&autoload=false",
	}
	if !slices.Equal(propsQueries, wantQueries) {
		t.Fatalf("strata /props queries=%v, want %v", propsQueries, wantQueries)
	}

	// 3. Модель llama через вариант: /api/swap разрешает в имя запуска l, POST /v1/chat/completions работает.
	resp, body, err = h.call(http.MethodPost, "/api/swap", `{"model":"l-ru"}`, h.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("swap l-ru: %v %v %s", err, resp, body)
	}
	var sw map[string]any
	if err := json.Unmarshal(body, &sw); err != nil || sw["model"] != "l" {
		t.Fatalf("swap l-ru body=%s", body)
	}
	resp, body, err = h.call(http.MethodPost, "/v1/chat/completions",
		`{"model":"l-ru","messages":[{"role":"user","content":"hi"}]}`, h.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("chat l-ru: %v %v %s", err, resp, body)
	}
}

// H27, AC14: переключение qwen4 -> qwen4-ru-soft -> qwen4-ru при длинном swap_cooldown (60s): PID тот же,
// один StartModel по журналу хоста, cooldown не начинался, X-Locallm-Wait-Ms < 1000.
func TestE2EVariantSwitchSamePID(t *testing.T) {
	dir := t.TempDir()
	sd := filepath.Join(dir, "strata")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("qwen4.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Qwen4-Actual",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	softBias := writeBiasJSON(t, filepath.Join(sd, "russian", "soft.json"), `[[1,false]]`)
	ruBias := writeBiasJSON(t, filepath.Join(sd, "russian", "ru.json"), `[[2,-50]]`)

	rec := filepath.Join(dir, "record.jsonl")
	h := &strataHost{rec: rec, port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{
		Dir:         dir,
		Port:        h.port,
		Cooldown:    "60s",
		NoServerExe: true,
		ModelsText: "version: 2\nruntimes:\n" +
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n  qwen4:\n    runtime: st\n    path: '{dir}\\strata\\install\\qwen4.json'\n" +
			"    args: ['--max-context', '8192']\n" +
			"    variants:\n" +
			"      ru-soft: {logit_bias_file: '" + softBias + "'}\n" +
			"      ru: {logit_bias_file: '" + ruBias + "'}\n",
	}, fakeupstream.RecordEnv+"="+rec)

	h.swap(t, "qwen4")
	_, pid0, st0 := h.adminState(t, "qwen4")
	if pid0 == 0 || st0 != "loaded" {
		t.Fatalf("initial state: pid=%d status=%q", pid0, st0)
	}
	starts0 := h.strataStarts(t)
	if len(starts0) != 1 {
		t.Fatalf("starts=%d, want 1", len(starts0))
	}

	for _, name := range []string{"qwen4", "qwen4-ru-soft", "qwen4-ru"} {
		resp, body, err := h.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"`+name+`","messages":[{"role":"user","content":"hi"}]}`, h.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("chat %s: %v %v %s", name, err, resp, body)
		}
		waitStr := resp.Header.Get("X-Locallm-Wait-Ms")
		waitMs, err := strconv.ParseInt(waitStr, 10, 64)
		if err != nil || waitMs >= 1000 {
			t.Fatalf("chat %s: X-Locallm-Wait-Ms=%q (%v), want < 1000", name, waitStr, err)
		}
	}

	resp, stRaw := h.admin(t, http.MethodGet, "/api/admin/state", "")
	stObj := adminObject(t, resp, stRaw, http.StatusOK)
	if stObj["state"] != "ready" || stObj["intent"] != nil || len(stObj["queue"].([]any)) != 0 {
		t.Fatalf("after switch state=%v intent=%v queue=%v", stObj["state"], stObj["intent"], stObj["queue"])
	}
	_, pid1, st1 := h.adminState(t, "qwen4")
	if pid1 != pid0 || st1 != "loaded" {
		t.Fatalf("after switch: pid=%d (was %d), status=%q", pid1, pid0, st1)
	}
	starts1 := h.strataStarts(t)
	if len(starts1) != 1 || starts1[0].PID != starts0[0].PID {
		t.Fatalf("strata starts changed: %+v -> %+v", starts0, starts1)
	}

	hostLog := readFile(t, filepath.Join(dir, "logs", "host.log"))
	if n := strings.Count(hostLog, `msg="llama-server started"`); n != 1 {
		t.Fatalf("host.log has %d start records, want 1:\n%s", n, hostLog)
	}
	if strings.Contains(hostLog, "model_cooldown") {
		t.Fatalf("host.log shows cooldown rejection:\n%s", hostLog)
	}
	for _, want := range []string{`model=qwen4`, `model=qwen4-ru-soft variant=ru-soft`, `model=qwen4-ru variant=ru`} {
		if !strings.Contains(hostLog, want) {
			t.Fatalf("host.log missing %q:\n%s", want, hostLog)
		}
	}

	var posts []strataReqRec
	for _, r := range readStrataRequestLines(t, rec) {
		if r.Method == http.MethodPost && r.Path == "/v1/chat/completions" {
			posts = append(posts, r)
		}
	}
	if len(posts) != 3 {
		t.Fatalf("strata POST count=%d, want 3", len(posts))
	}
	if strings.Contains(posts[0].Body, "logit_bias") {
		t.Fatalf("launch request got unexpected logit_bias: %s", posts[0].Body)
	}
	if !strings.Contains(posts[1].Body, `"logit_bias":[[1,false]]`) || !strings.Contains(posts[2].Body, `"logit_bias":[[2,-50]]`) {
		t.Fatalf("variant bodies: [1]=%s [2]=%s", posts[1].Body, posts[2].Body)
	}
}

// H33 (а) — AC13; (б) — AC11, AC12; (г) — AC27: «Применить файл» при прежнем ETag.
func TestE2EApplyFileSameETag(t *testing.T) {
	t.Run("a bias file replaced same ETag", func(t *testing.T) {
		dir := t.TempDir()
		sd := filepath.Join(dir, "strata")
		testutil.FakeStrata(t, sd,
			testutil.WithFakeStrataExe(),
			testutil.WithFakeStrataRunConfig("t.json", map[string]any{
				"exe":        "component:strata-engine",
				"tokenizer":  `C:\Strata\tok`,
				"model_name": "T-Model",
				"args":       []string{"--max-context", "8192"},
			}),
		)
		biasPath := writeBiasJSON(t, filepath.Join(sd, "russian", "a.json"), `[[1,false],[2,-5]]`)
		rec := filepath.Join(dir, "record.jsonl")
		e := startServingWith(t, testConf{
			Dir:         dir,
			Port:        testutil.FreePort(t),
			NoServerExe: true,
			ModelsText: "version: 2\nruntimes:\n" +
				"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
				"models:\n  t:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
				"    args: ['--max-context', '8192']\n" +
				"    variants:\n      a: {logit_bias_file: '" + biasPath + "'}\n",
		}, fakeupstream.RecordEnv+"="+rec)

		etag0 := e.modelsETag(t)
		writeBiasJSON(t, biasPath, `[[7,-10]]`)

		resp, body := e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		v := adminObject(t, resp, body, http.StatusOK)
		if v["etag"] != etag0 {
			t.Fatalf("reload etag=%v, want %v", v["etag"], etag0)
		}

		resp, body = e.admin(t, http.MethodGet, "/api/admin/models", "")
		mv := adminObject(t, resp, body, http.StatusOK)
		variants := mv["models"].([]any)[0].(map[string]any)["variants"].([]any)
		if got := variants[0].(map[string]any)["entries"]; got != float64(1) {
			t.Fatalf("entries after reload=%v, want 1", got)
		}

		resp, body, err := e.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t-a","messages":[{"role":"user","content":"hi"}]}`, e.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("chat t-a: %v %v %s", err, resp, body)
		}
		var gotBody string
		for _, r := range readStrataRequestLines(t, rec) {
			if r.Method == http.MethodPost && r.Path == "/v1/chat/completions" {
				gotBody = r.Body
			}
		}
		if !strings.Contains(gotBody, `"logit_bias":[[7,-10]]`) {
			t.Fatalf("fakeupstream received %s, want updated bias [[7,-10]]", gotBody)
		}
	})

	t.Run("b runtime folder renamed unloaded and restart", func(t *testing.T) {
		dir := t.TempDir()
		sd := filepath.Join(dir, "strata")
		testutil.FakeStrata(t, sd,
			testutil.WithFakeStrataExe(),
			testutil.WithFakeStrataRunConfig("t.json", map[string]any{
				"exe":        "component:strata-engine",
				"tokenizer":  `C:\Strata\tok`,
				"model_name": "T-Model",
				"args":       []string{"--max-context", "8192"},
			}),
		)
		biasPath := writeBiasJSON(t, filepath.Join(sd, "russian", "a.json"), `[[1,false]]`)
		rec := filepath.Join(dir, "record.jsonl")
		e := startServingWith(t, testConf{
			Dir:         dir,
			Port:        testutil.FreePort(t),
			NoServerExe: true,
			ModelsText: "version: 2\nruntimes:\n" +
				"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
				"models:\n  t:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
				"    args: ['--max-context', '8192']\n" +
				"    variants:\n      a: {logit_bias_file: '" + biasPath + "'}\n",
		}, fakeupstream.RecordEnv+"="+rec)

		moved := sd + "-away"
		if err := os.Rename(sd, moved); err != nil {
			t.Fatal(err)
		}
		resp, body := e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)

		resp, body = e.admin(t, http.MethodGet, "/api/admin/models", "")
		mv := adminObject(t, resp, body, http.StatusOK)
		if rt := mv["runtimes"].([]any)[0].(map[string]any); rt["available"] != false {
			t.Fatalf("runtime available=%v, want false", rt["available"])
		}
		if ids := e.modelIDs(t); !slices.Equal(ids, []string{"t", "t-a"}) {
			t.Fatalf("/v1/models ids=%v, want [t t-a]", ids)
		}

		resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"t"}`, e.key)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "runtime_unavailable") {
			t.Fatalf("swap unavailable: %v %v %s", err, resp, body)
		}

		// Перезапуск хоста при переименованной папке: хост стартует (GET /health — 200), а не выходит с кодом 2.
		e = e.restart(t, fakeupstream.RecordEnv+"="+rec)
		if ids := e.modelIDs(t); !slices.Equal(ids, []string{"t", "t-a"}) {
			t.Fatalf("after restart /v1/models ids=%v, want [t t-a]", ids)
		}

		// Папка возвращена, reload — проверяем GET /api/admin/models, загрузку и logit_bias запроса в записи fakeupstream.
		if err := os.Rename(moved, sd); err != nil {
			t.Fatal(err)
		}
		resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)

		resp, body = e.admin(t, http.MethodGet, "/api/admin/models", "")
		mv = adminObject(t, resp, body, http.StatusOK)
		if rt := mv["runtimes"].([]any)[0].(map[string]any); rt["available"] != true || rt["stale"] != false || rt["problem"] != "" {
			t.Fatalf("restored runtime=%v", rt)
		}
		variants := mv["models"].([]any)[0].(map[string]any)["variants"].([]any)
		if got := variants[0].(map[string]any)["entries"]; got != float64(1) {
			t.Fatalf("entries after restore reload=%v, want 1", got)
		}

		h := &strataHost{e2eHost: e, rec: rec}
		h.swap(t, "t")
		resp, body, err = e.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t-a","messages":[{"role":"user","content":"hi"}]}`, e.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("chat t-a after restore: %v %v %s", err, resp, body)
		}
		var posts []strataReqRec
		for _, r := range readStrataRequestLines(t, rec) {
			if r.Method == http.MethodPost && r.Path == "/v1/chat/completions" {
				posts = append(posts, r)
			}
		}
		if len(posts) == 0 || !strings.Contains(posts[len(posts)-1].Body, `"logit_bias":[[1,false]]`) {
			t.Fatalf("last chat POST after restore=%+v, want logit_bias [[1,false]]", posts)
		}
	})

	t.Run("g loaded model runtime folder renamed", func(t *testing.T) {
		dir := t.TempDir()
		sdReal := filepath.Join(dir, "strata-real")
		sdLink := filepath.Join(dir, "strata-link")
		testutil.FakeStrata(t, sdReal,
			testutil.WithFakeStrataExe(),
			testutil.WithFakeStrataRunConfig("t.json", map[string]any{
				"exe":        "component:strata-engine",
				"tokenizer":  `C:\Strata\tok`,
				"model_name": "T-Model",
				"args":       []string{"--max-context", "8192"},
			}),
		)
		writeBiasJSON(t, filepath.Join(sdReal, "russian", "a.json"), `[[1,false],[2,-5]]`)
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", sdLink, sdReal).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v\n%s", err, out)
		}

		rec := filepath.Join(dir, "record.jsonl")
		h := &strataHost{rec: rec, port: testutil.FreePort(t)}
		h.e2eHost = startServingWith(t, testConf{
			Dir:         dir,
			Port:        h.port,
			NoServerExe: true,
			ModelsText: "version: 2\nruntimes:\n" +
				"  st:\n    kind: strata\n    dir: '{dir}\\strata-link'\n" +
				"models:\n  t:\n    runtime: st\n    path: '{dir}\\strata-link\\install\\t.json'\n" +
				"    args: ['--max-context', '8192']\n" +
				"    variants:\n      a: {logit_bias_file: '{dir}\\strata-link\\russian\\a.json'}\n",
		}, fakeupstream.RecordEnv+"="+rec)

		h.swap(t, "t")
		_, pidBefore, stBefore := h.adminState(t, "t")
		if pidBefore == 0 || stBefore != "loaded" {
			t.Fatalf("loaded state: pid=%d status=%q", pidBefore, stBefore)
		}
		countPosts := func() int {
			n := 0
			for _, r := range readStrataRequestLines(t, rec) {
				if r.Method == http.MethodPost {
					n++
				}
			}
			return n
		}
		if n := countPosts(); n != 0 {
			t.Fatalf("initial POST count=%d, want 0", n)
		}

		// Папка рантайма вместе со списками переименована, пока модель загружена.
		moved := sdLink + "-away"
		if err := os.Rename(sdLink, moved); err != nil {
			t.Fatal(err)
		}
		resp, body := h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)

		curModel, pidAfter, curStatus := h.adminState(t, "t")
		if curModel != "t" || pidAfter != pidBefore || curStatus != "loaded" {
			t.Fatalf("after reload: model=%q pid=%d (was %d) status=%q", curModel, pidAfter, pidBefore, curStatus)
		}

		// Запрос через t-a: 503 variant_unavailable, рантайм ничего не получает, Lease отпущен (inflight 0).
		resp, body, err := h.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t-a","messages":[{"role":"user","content":"hi"}]}`, h.key)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("chat t-a: %v %v %s", err, resp, body)
		}
		wantError(t, resp, body, http.StatusServiceUnavailable, "variant_unavailable")
		if n := countPosts(); n != 0 {
			t.Fatalf("upstream received %d POSTs after variant_unavailable, want 0", n)
		}
		schedtest.Eventually(t, 5*time.Second, func() bool {
			resp, stBody := h.admin(t, http.MethodGet, "/api/admin/state", "")
			stObj := adminObject(t, resp, stBody, http.StatusOK)
			return stObj["inflight"] == float64(0)
		})

		// Запрос с именем запуска t: 200.
		resp, body, err = h.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t","messages":[{"role":"user","content":"hi"}]}`, h.key)
		if err != nil || resp.StatusCode != http.StatusOK || countPosts() != 1 {
			t.Fatalf("chat launch t: %v %v %s (posts=%d)", err, resp, body, countPosts())
		}

		// Папка возвращена, reload — запрос через t-a доходит до рантайма со списком.
		if err := os.Rename(moved, sdLink); err != nil {
			t.Fatal(err)
		}
		resp, body = h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)

		resp, body, err = h.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t-a","messages":[{"role":"user","content":"hi"}]}`, h.key)
		if err != nil || resp.StatusCode != http.StatusOK || countPosts() != 2 {
			t.Fatalf("chat t-a after restore: %v %v %s (posts=%d)", err, resp, body, countPosts())
		}
		var posts []strataReqRec
		for _, r := range readStrataRequestLines(t, rec) {
			if r.Method == http.MethodPost && r.Path == "/v1/chat/completions" {
				posts = append(posts, r)
			}
		}
		if len(posts) != 2 || !strings.Contains(posts[len(posts)-1].Body, `"logit_bias":[[1,false],[2,-5]]`) {
			t.Fatalf("chat POSTs=%+v, want 2 with last logit_bias [[1,false],[2,-5]]", posts)
		}
	})

	t.Run("source inside host run dir refused", func(t *testing.T) {
		dir := t.TempDir()
		sd := filepath.Join(dir, "strata")
		testutil.FakeStrata(t, sd,
			testutil.WithFakeStrataExe(),
			testutil.WithFakeStrataRunConfig("t.json", map[string]any{
				"exe":        "component:strata-engine",
				"tokenizer":  `C:\Strata\tok`,
				"model_name": "T-Model",
				"args":       []string{"--max-context", "8192"},
			}),
		)
		baseModels := "version: 2\nruntimes:\n" +
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n  t:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
			"    args: ['--max-context', '8192']\n"
		e := startServingWith(t, testConf{
			Dir:         dir,
			Port:        testutil.FreePort(t),
			NoServerExe: true,
			ModelsText:  baseModels,
		})

		runSub := filepath.Join(dir, "run", "m-61")
		inRunCfg := filepath.Join(runSub, "config.json")
		cfgBytes, err := json.MarshalIndent(map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "A-InRun",
			"args":       []string{"--max-context", "16384"},
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(runSub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inRunCfg, cfgBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		inRunBias := writeBiasJSON(t, filepath.Join(runSub, "bias.json"), `[[1,false]]`)
		biasOrig, err := os.ReadFile(inRunBias)
		if err != nil {
			t.Fatal(err)
		}

		modelsPath := filepath.Join(dir, "models.yaml")
		modelsWithInRunCfg := strings.ReplaceAll(baseModels, "{dir}", dir) +
			"  a:\n    runtime: st\n    path: '" + inRunCfg + "'\n"
		if err := os.WriteFile(modelsPath, []byte(modelsWithInRunCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, body := e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		wantError(t, resp, body, http.StatusUnprocessableEntity, "config_invalid")
		if !strings.Contains(string(body), "file cannot be inside a host service directory") {
			t.Fatalf("reload error=%s, want run directory refusal", body)
		}
		if ids := e.modelIDs(t); !slices.Equal(ids, []string{"t"}) {
			t.Fatalf("/v1/models ids=%v, want [t]", ids)
		}

		modelsWithInRunBias := strings.ReplaceAll(baseModels, "{dir}", dir) +
			"    variants:\n      v: {logit_bias_file: '" + inRunBias + "'}\n"
		if err := os.WriteFile(modelsPath, []byte(modelsWithInRunBias), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		wantError(t, resp, body, http.StatusUnprocessableEntity, "config_invalid")
		if !strings.Contains(string(body), "file cannot be inside a host service directory") {
			t.Fatalf("reload bias error=%s, want run directory refusal", body)
		}
		if ids := e.modelIDs(t); !slices.Equal(ids, []string{"t"}) {
			t.Fatalf("/v1/models ids=%v, want [t]", ids)
		}

		// Прежняя модель по-прежнему загружается, файлы в run не изменены.
		h := &strataHost{e2eHost: e}
		h.swap(t, "t")
		if got, err := os.ReadFile(inRunCfg); err != nil || !slices.Equal(got, cfgBytes) {
			t.Fatalf("in-run config.json modified: err=%v", err)
		}
		if got, err := os.ReadFile(inRunBias); err != nil || !slices.Equal(got, biasOrig) {
			t.Fatalf("in-run bias.json modified: err=%v", err)
		}
	})

	// Sol R4 (AC21): исходник новой модели A лежит в run\<ключ B>\config.json уже настроенной и запускавшейся B;
	// «Применить файл» с A отклонён (422), затем загрузка B — исходник A не уничтожен (сохранён в .bak байт в байт),
	// о нём есть предупреждение в журнале хоста, B запущена.
	t.Run("rejected apply then load B keeps source of A", func(t *testing.T) {
		dir := t.TempDir()
		sd := filepath.Join(dir, "strata")
		testutil.FakeStrata(t, sd,
			testutil.WithFakeStrataExe(),
			testutil.WithFakeStrataRunConfig("t.json", map[string]any{
				"exe":        "component:strata-engine",
				"tokenizer":  `C:\Strata\tok`,
				"model_name": "T-Model",
				"args":       []string{"--max-context", "8192"},
			}),
		)
		baseModels := "version: 2\nruntimes:\n" +
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n  b:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
			"  c:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n"
		h := &strataHost{port: testutil.FreePort(t)}
		h.e2eHost = startServingWith(t, testConf{
			Dir:         dir,
			Port:        h.port,
			NoServerExe: true,
			ModelsText:  baseModels,
		})
		// B уже запускалась: в run\m-62\ лежат файлы хоста; затем загружена другая модель.
		h.swap(t, "b")
		h.swap(t, "c")
		runSubB := filepath.Join(dir, "run", "m-62")
		srcA := filepath.Join(runSubB, "config.json")
		aBytes, err := json.MarshalIndent(map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "A-Only-Copy",
			"args":       []string{"--max-context", "16384"},
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(srcA, aBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		modelsPath := filepath.Join(dir, "models.yaml")
		withA := strings.ReplaceAll(baseModels, "{dir}", dir) + "  a:\n    runtime: st\n    path: '" + srcA + "'\n"
		if err := os.WriteFile(modelsPath, []byte(withA), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, body := h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		wantError(t, resp, body, http.StatusUnprocessableEntity, "config_invalid")
		if !strings.Contains(string(body), "file cannot be inside a host service directory") {
			t.Fatalf("reload error=%s, want run directory refusal", body)
		}
		if ids := h.modelIDs(t); !slices.Equal(ids, []string{"b", "c"}) {
			t.Fatalf("/v1/models ids after refusal=%v, want [b c]", ids)
		}

		h.swap(t, "b")
		if model, pid, st := h.adminState(t, "b"); model != "b" || pid == 0 || st != "loaded" {
			t.Fatalf("B state: model=%q pid=%d status=%q", model, pid, st)
		}
		baks, _ := filepath.Glob(filepath.Join(runSubB, "config.json.user-*.bak"))
		if len(baks) != 1 {
			t.Fatalf("backups of A's source %q, want 1", baks)
		}
		if got, err := os.ReadFile(baks[0]); err != nil || !slices.Equal(got, aBytes) {
			t.Fatalf("A's source not preserved byte for byte: err=%v got=%s", err, got)
		}
		if got, err := os.ReadFile(srcA); err != nil || strings.Contains(string(got), "A-Only-Copy") {
			t.Fatalf("derived config of B not written: err=%v", err)
		}
		hostLog := readFile(t, filepath.Join(dir, "logs", "host.log"))
		if !strings.Contains(hostLog, "run file not written by the host preserved as backup") || !strings.Contains(hostLog, filepath.Base(baks[0])) {
			t.Fatalf("host.log has no backup warning for %s:\n%s", baks[0], hostLog)
		}
	})
}

// Q3 (AC30): e2e «изменение run-конфига → загрузка → Применить файл» на поддельной Strata →
// /v1/models отдаёт новый контекст и модальности, PID процесса прежний.
func TestE2EApplyFileUpdatesModelsMeta(t *testing.T) {
	dir := t.TempDir()
	sd := filepath.Join(dir, "strata")
	rcPath := filepath.Join(sd, "install", "q.json")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("q.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "Q-E2E",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	biasPath := writeBiasJSON(t, filepath.Join(sd, "russian", "ru.json"), `[[1,false]]`)
	rec := filepath.Join(dir, "record.jsonl")
	h := &strataHost{rec: rec, port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{
		Dir:         dir,
		Port:        h.port,
		NoServerExe: true,
		ModelsText: "version: 2\nruntimes:\n" +
			"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n  q:\n    runtime: st\n    path: '{dir}\\strata\\install\\q.json'\n" +
			"    variants:\n      ru: {logit_bias_file: '" + biasPath + "'}\n",
	}, fakeupstream.RecordEnv+"="+rec)

	// 1. Изменение run-конфига на диске: контекст 8192 -> 65536 и добавление vision.
	updatedRC, err := json.MarshalIndent(map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\tok`,
		"model_name": "Q-E2E",
		"args":       []string{"--max-context", "65536"},
		"vision":     map[string]any{"gpu": false},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rcPath, updatedRC, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Загрузка модели.
	h.swap(t, "q")
	_, pidBefore, stBefore := h.adminState(t, "q")
	if pidBefore == 0 || stBefore != "loaded" {
		t.Fatalf("after load: pid=%d status=%q", pidBefore, stBefore)
	}

	// 3. «Применить файл».
	resp, body := h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
	adminObject(t, resp, body, http.StatusOK)

	_, pidAfter, stAfter := h.adminState(t, "q")
	if pidAfter != pidBefore || stAfter != "loaded" {
		t.Fatalf("after reload: pid=%d (was %d) status=%q", pidAfter, pidBefore, stAfter)
	}

	// 4. Проверка /v1/models (и имени запуска, и варианта).
	resp, body, err = h.call(http.MethodGet, "/v1/models", "", h.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models: %v %v %s", err, resp, body)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]any{}
	for _, it := range list.Data {
		if id, ok := it["id"].(string); ok {
			found[id] = it
		}
	}
	for _, id := range []string{"q", "q-ru"} {
		it := found[id]
		if it == nil {
			t.Fatalf("/v1/models missing %q: %s", id, body)
		}
		if it["context_length"] != float64(65536) {
			t.Fatalf("/v1/models %s context_length=%v, want 65536", id, it["context_length"])
		}
		meta, _ := it["meta"].(map[string]any)
		if meta["n_ctx"] != float64(65536) {
			t.Fatalf("/v1/models %s meta.n_ctx=%v, want 65536", id, meta["n_ctx"])
		}
		arch, _ := it["architecture"].(map[string]any)
		if !reflect.DeepEqual(arch["input_modalities"], []any{"text", "image"}) {
			t.Fatalf("/v1/models %s input_modalities=%v, want [text image]", id, arch["input_modalities"])
		}
	}
}
