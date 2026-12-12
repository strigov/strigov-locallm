package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/testutil"
)

// apiErr — тело ответа об ошибке: error.code и error.message.
func apiErr(t *testing.T, what string, body []byte) (code, msg string) {
	t.Helper()
	var v struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v %s", what, err, body)
	}
	return v.Error.Code, v.Error.Message
}

// modelStatus — status модели id из GET /models.
func (e *e2eHost) modelStatus(t *testing.T, id string) map[string]any {
	t.Helper()
	resp, body, err := e.call(http.MethodGet, "/models", "", e.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /models: %v %v %s", err, resp, body)
	}
	var v struct {
		Data []struct {
			ID     string         `json:"id"`
			Status map[string]any `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("GET /models: %v %s", err, body)
	}
	for _, m := range v.Data {
		if m.ID == id {
			return m.Status
		}
	}
	t.Fatalf("GET /models: no %q in %s", id, body)
	return nil
}

// H36, AC11: POST /models/load модели недоступного рантайма, когда загружена другая модель, — сразу 503
// model_load_failed с текстом, как у /v1/chat/completions; загруженная модель остаётся, метки failed нет.
// На паузе — 503 host_paused; модель доступного рантайма — 200 {"success":true}.
func TestH36ModelsLoadRuntimeUnavailable(t *testing.T) {
	dir := t.TempDir()
	fakeLlama(t, filepath.Join(dir, "llama"))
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
	biasPath := writeBiasJSON(t, filepath.Join(dir, "bias", "a.json"), `[[1,false]]`)
	e := startServingWith(t, testConf{
		Dir:         dir,
		Port:        testutil.FreePort(t),
		NoServerExe: true,
		ModelsText: "version: 2\nruntimes:\n" +
			"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
			"  fakestrata:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
			"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n" +
			"  t:\n    runtime: fakestrata\n    path: '{dir}\\strata\\install\\t.json'\n" +
			"    args: ['--max-context', '8192']\n" +
			"    variants:\n      ru: {logit_bias_file: '" + biasPath + "'}\n",
	})

	const (
		wantGone  = `model "t" failed to load (exit code -1): runtime_unavailable: runtime "fakestrata" is not available: folder does not exist`
		wantApply = `model "t" failed to load (exit code -1): runtime_unavailable: runtime "fakestrata" was not available when the models were applied; apply the models file again`
	)

	post := func(path, model string) (int, []byte) {
		t.Helper()
		resp, body, err := e.call(http.MethodPost, path, `{"model":"`+model+`"}`, e.key)
		if err != nil {
			t.Fatalf("POST %s %s: %v", path, model, err)
		}
		return resp.StatusCode, body
	}
	loadA := func() int {
		t.Helper()
		if st, body := post("/models/load", "a"); st != http.StatusOK || strings.TrimSpace(string(body)) != `{"success":true}` {
			t.Fatalf("/models/load a: %d %s", st, body)
		}
		return e.waitReady(t, "a")
	}
	// refused — /models/load name: 503 model_load_failed с текстом want; a готова с прежним PID, у t нет метки failed.
	refused := func(name, want string, pid int) {
		t.Helper()
		st, body := post("/models/load", name)
		code, msg := apiErr(t, "/models/load "+name, body)
		if st != http.StatusServiceUnavailable || code != "model_load_failed" || msg != want {
			t.Fatalf("/models/load %s: %d %q %q, want 503 model_load_failed %q", name, st, code, msg, want)
		}
		if state, m, p := e.status(t); state != "ready" || m != "a" || p != pid {
			t.Fatalf("after /models/load %s: state %q model %q pid %d, want ready a %d", name, state, m, p, pid)
		}
		if s := e.modelStatus(t, "t"); s["value"] != "unloaded" || s["failed"] != nil {
			t.Fatalf("t status after /models/load %s: %v, want unloaded without failed", name, s)
		}
	}
	// chat — /v1/chat/completions к t: 503 model_load_failed с текстом want.
	chat := func(want string) {
		t.Helper()
		resp, body, err := e.call(http.MethodPost, "/v1/chat/completions",
			`{"model":"t","messages":[{"role":"user","content":"hi"}]}`, e.key)
		if err != nil {
			t.Fatal(err)
		}
		code, msg := apiErr(t, "chat t", body)
		if resp.StatusCode != http.StatusServiceUnavailable || code != "model_load_failed" || msg != want {
			t.Fatalf("chat t: %d %q %q, want 503 model_load_failed %q", resp.StatusCode, code, msg, want)
		}
	}

	pid := loadA()

	// Папка рантайма переименована, «Применить файл».
	moved := sd + "-away"
	if err := os.Rename(sd, moved); err != nil {
		t.Fatal(err)
	}
	resp, body := e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
	adminObject(t, resp, body, http.StatusOK)

	refused("t", wantGone, pid)
	refused("t-ru", wantGone, pid)

	// Модель доступного рантайма — 200 {"success":true}, как в v2; загружена прежняя a.
	if st, body := post("/models/load", "a"); st != http.StatusOK || strings.TrimSpace(string(body)) != `{"success":true}` {
		t.Fatalf("/models/load a: %d %s", st, body)
	}
	if p := e.waitReady(t, "a"); p != pid {
		t.Fatalf("a pid %d after reload of loaded a, want %d", p, pid)
	}

	// Пауза важнее: 503 host_paused.
	resp, body = e.admin(t, http.MethodPost, "/api/admin/pause", `{}`)
	adminObject(t, resp, body, http.StatusOK)
	st, body := post("/models/load", "t")
	if code, _ := apiErr(t, "/models/load t paused", body); st != http.StatusServiceUnavailable || code != "host_paused" {
		t.Fatalf("/models/load t paused: %d %s, want 503 host_paused", st, body)
	}
	resp, body = e.admin(t, http.MethodPost, "/api/admin/resume", `{}`)
	adminObject(t, resp, body, http.StatusOK)

	// Тот же текст получает /v1/chat/completions; метку failed, поставленную отказом загрузки, снимает unload.
	chat(wantGone)
	if st, body := post("/models/unload", "t"); st != http.StatusOK {
		t.Fatalf("/models/unload t: %d %s", st, body)
	}
	pid = loadA()

	// Папка возвращена без «Применить файл»: текст D8.
	if err := os.Rename(moved, sd); err != nil {
		t.Fatal(err)
	}
	refused("t", wantApply, pid)
	chat(wantApply)
}
