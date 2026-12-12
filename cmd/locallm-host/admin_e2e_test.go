package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// adminKey — ключ администратора, который хост создал в <dir>\admin-key.txt.
func (e *e2eHost) adminKey(t *testing.T) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(readFile(t, filepath.Join(e.dir, "admin-key.txt"))), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// admin — запрос к /api/admin/* хоста с ключом администратора; POST и PUT — с Content-Type: application/json;
// hdr — пары имя, значение.
func (e *e2eHost) admin(t *testing.T, method, path, body string, hdr ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.adminKey(t))
	if method == http.MethodPost || method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := e2eClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

// adminObject — ответ /api/admin/* со статусом want как объект.
func adminObject(t *testing.T, resp *http.Response, body []byte, want int) map[string]any {
	t.Helper()
	var v map[string]any
	if resp.StatusCode != want || json.Unmarshal(body, &v) != nil {
		t.Fatalf("status %d, body %s; want %d", resp.StatusCode, body, want)
	}
	return v
}

// Сквозной тест (§15): ключ администратора создан хостом; GET и PUT /api/admin/models с If-Match добавляют модель c
// (--chunks 5) в models.yaml (с копией .bak), она сразу видна в /v1/models, и на неё работает пересадка /api/swap.
func TestE2EAdminPutNewModelAndSwap(t *testing.T) {
	dir := t.TempDir()
	models := filepath.Join(dir, "models")
	e := startServingWith(t, testConf{Dir: dir, DefaultModel: "a", ModelsMode: "file",
		Extra: "models_dirs: ['" + models + "']\n"})
	e.waitReady(t, "a")
	testutil.StubFile(t, filepath.Join(models, "c.gguf"))
	resp, body := e.admin(t, http.MethodGet, "/api/admin/models", "")
	etag := resp.Header.Get("ETag")
	if v := adminObject(t, resp, body, http.StatusOK); etag == "" || v["mode"] != "file" {
		t.Fatalf("GET /api/admin/models: %q %v", etag, v)
	}
	doc, err := json.Marshal(map[string]any{"models": []map[string]any{
		{"id": "a", "path": filepath.Join(models, "a.gguf"), "args": []string{}},
		{"id": "b", "path": filepath.Join(models, "b.gguf"), "args": []string{}},
		{"id": "c", "path": filepath.Join(models, "c.gguf"), "args": []string{"--chunks", "5"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	resp, body = e.admin(t, http.MethodPut, "/api/admin/models", string(doc))
	adminObject(t, resp, body, http.StatusPreconditionRequired)
	resp, body = e.admin(t, http.MethodPut, "/api/admin/models", string(doc), "If-Match", etag)
	if v := adminObject(t, resp, body, http.StatusOK); v["etag"] == etag || resp.Header.Get("ETag") != v["etag"] {
		t.Fatalf("PUT: %v", v)
	}
	if ids := e.modelIDs(t); !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("/v1/models after PUT: %v", ids)
	}
	resp, body, err = e.call(http.MethodPost, "/api/swap", `{"model":"c"}`, e.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("swap to c: %v %v %s", err, resp, body)
	}
	if n := e.completionTokens(t, "c"); n != 5 {
		t.Fatalf("model c answered with %d tokens, want 5 (--chunks 5)", n)
	}
	if text := readFile(t, filepath.Join(dir, "models.yaml")); !strings.Contains(text, "c.gguf") || !strings.Contains(text, "--chunks") {
		t.Fatalf("models.yaml:\n%s", text)
	}
	if baks, err := filepath.Glob(filepath.Join(dir, "models.yaml.*.bak")); err != nil || len(baks) != 1 {
		t.Fatalf("backups %v %v", baks, err)
	}
	out := e.p.out.String()
	if !strings.Contains(out, `msg="models applied" op=put actor=admin_api`) || strings.Contains(out, e.adminKey(t)) {
		t.Fatalf("host log must have the save line and never the admin key:\n%s", out)
	}
}

// Сквозной тест (§15, H13): пауза через API записана в state.json и переживает перезапуск: после TerminateProcess
// новый хост с тем же каталогом стартует на паузе, default_model не грузит (строка журнала), клиентам отвечает
// 503 host_paused; снятие паузы записывается, и модель снова грузится.
func TestE2EPauseSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	e := startServingWith(t, testConf{Dir: dir, DefaultModel: "a"})
	e.waitReady(t, "a")
	resp, body := e.admin(t, http.MethodPost, "/api/admin/pause", `{}`)
	if v := adminObject(t, resp, body, http.StatusOK); v["paused"] != true || v["persisted"] != true {
		t.Fatalf("pause: %v", v)
	}
	if st, ok, err := config.ReadState(state); err != nil || !ok || !st.Paused || st.By != "admin_api" {
		t.Fatalf("state.json after pause: %+v %v %v", st, ok, err)
	}
	if err := e.p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	e.p.waitExit(t, 20*time.Second)

	e2 := startServingWith(t, testConf{Dir: dir, DefaultModel: "a"})
	if out := e2.p.out.String(); !strings.Contains(out, `msg="default model skipped: host is paused" model=a`) ||
		!strings.Contains(out, "paused=true") {
		t.Fatalf("second start:\n%s", out)
	}
	if st, model, _ := e2.status(t); st != "empty" || model != "" {
		t.Fatalf("second start: state %q, model %q", st, model)
	}
	resp, body, err := e2.call(http.MethodPost, "/v1/chat/completions", `{"model":"a","messages":[{"role":"user","content":"hi"}]}`, e2.key)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "host_paused") {
		t.Fatalf("chat on pause: %v %v %s", err, resp, body)
	}
	resp, body = e2.admin(t, http.MethodPost, "/api/admin/resume", `{}`)
	if v := adminObject(t, resp, body, http.StatusOK); v["paused"] != false || v["persisted"] != true {
		t.Fatalf("resume: %v", v)
	}
	if st, ok, err := config.ReadState(state); err != nil || !ok || st.Paused {
		t.Fatalf("state.json after resume: %+v %v %v", st, ok, err)
	}
	if n := e2.completionTokens(t, "a"); n != 20 {
		t.Fatalf("after resume: %d tokens", n)
	}
}

// H31 (г), AC6: тот же PUT, что в TestE2EAdminPutNewModelAndSwap, к опорному документу версии 1 пишет models.yaml
// версии 2 — один рантайм llama из прежнего llama.server_exe, у a, b, c — runtime: llama; каталог и командная строка c
// после PUT те же и после повторного старта хоста с записанным файлом.
func TestE2EAdminPutV2FormWritesVersion2(t *testing.T) {
	dir := t.TempDir()
	models := filepath.Join(dir, "models")
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	exe := testutil.BuildFakeUpstream(t)
	e := startServingWith(t, testConf{Dir: dir, DefaultModel: "a", ModelsMode: "file", ServerExe: exe,
		Extra: "models_dirs: ['" + models + "']\n"}, "LOCALLM_FAKE_RECORD="+rec)
	e.waitReady(t, "a")
	testutil.StubFile(t, filepath.Join(models, "c.gguf"))
	doc, err := json.Marshal(map[string]any{"models": []map[string]any{
		{"id": "a", "path": filepath.Join(models, "a.gguf"), "args": []string{}},
		{"id": "b", "path": filepath.Join(models, "b.gguf"), "args": []string{}},
		{"id": "c", "path": filepath.Join(models, "c.gguf"), "args": []string{"--chunks", "5"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	resp, body := e.admin(t, http.MethodGet, "/api/admin/models", "")
	adminObject(t, resp, body, http.StatusOK)
	resp, body = e.admin(t, http.MethodPut, "/api/admin/models", string(doc), "If-Match", resp.Header.Get("ETag"))
	adminObject(t, resp, body, http.StatusOK)

	d, errs := config.ParseModels([]byte(readFile(t, filepath.Join(dir, "models.yaml"))))
	if errs != nil || d.Version != 2 || len(d.Runtimes) != 1 {
		t.Fatalf("models.yaml %+v %v", d, errs)
	}
	if r := d.Runtimes[0]; r.ID != "llama" || r.Kind != "llama" || !strings.EqualFold(r.Dir, filepath.Dir(exe)) ||
		!strings.EqualFold(r.Exe, filepath.Base(exe)) {
		t.Fatalf("runtime %+v, want llama llama %s %s", r, filepath.Dir(exe), filepath.Base(exe))
	}
	var ids []string
	for _, m := range d.Models {
		ids = append(ids, m.ID)
		if m.Runtime != "llama" {
			t.Fatalf("model %s: runtime %q", m.ID, m.Runtime)
		}
	}
	if slices.Sort(ids); !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("models %v", ids)
	}

	// каталог (GET /api/admin/models) и командная строка c после пересадки
	catalog := func(e *e2eHost) map[string]any {
		t.Helper()
		resp, body := e.admin(t, http.MethodGet, "/api/admin/models", "")
		v := adminObject(t, resp, body, http.StatusOK)
		out := map[string]any{}
		for _, m := range v["models"].([]any) {
			mm := m.(map[string]any)
			out[mm["id"].(string)] = []any{mm["runtime"], mm["path"], mm["args"]}
		}
		return out
	}
	lastArgs := func(e *e2eHost) []string {
		t.Helper()
		resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"c"}`, e.key)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("swap to c: %v %v %s", err, resp, body)
		}
		r := records(t, rec)
		if len(r) == 0 || !strings.EqualFold(r[len(r)-1].Exe, exe) {
			t.Fatalf("launches %+v", r)
		}
		return r[len(r)-1].Args
	}
	cat := catalog(e)
	want := map[string]any{
		"a": []any{"llama", filepath.Join(models, "a.gguf"), []any{}},
		"b": []any{"llama", filepath.Join(models, "b.gguf"), []any{}},
		"c": []any{"llama", filepath.Join(models, "c.gguf"), []any{"--chunks", "5"}},
	}
	if !jsonEqual(cat, want) {
		t.Fatalf("catalog after PUT %v", cat)
	}
	argsC := lastArgs(e)
	if !slices.Contains(argsC, "--chunks") || !slices.Contains(argsC, filepath.Join(models, "c.gguf")) {
		t.Fatalf("command line of c %q", argsC)
	}
	e = e.restart(t, "LOCALLM_FAKE_RECORD="+rec)
	if got := catalog(e); !jsonEqual(got, cat) {
		t.Fatalf("catalog after restart %v, after PUT %v", got, cat)
	}
	if got := lastArgs(e); !slices.Equal(got, argsC) {
		t.Fatalf("command line of c after restart %q, after PUT %q", got, argsC)
	}
}

// jsonEqual — равенство значений после JSON (map и срезы из разбора ответа).
func jsonEqual(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
