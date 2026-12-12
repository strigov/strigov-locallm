package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// localToken — сессия с ПК (п. 13 F2): второй запуск exe просит первый открыть панель, сборка e2efault дописывает
// адрес в файл urls (LOCALLM_E2E_OPENURL первого хоста), код из #otp= меняется на сессию.
func (e *e2eHost) localToken(t *testing.T, urls string) string {
	t.Helper()
	second := startHost(t, []string{"--config", filepath.Join(e.dir, "locallm.yaml")})
	if code := second.waitExit(t, 20*time.Second); code != 0 {
		t.Fatalf("second instance: exit code %d; output:\n%s", code, second.out.String())
	}
	lines := strings.Split(strings.TrimSpace(readFile(t, urls)), "\n")
	m := regexp.MustCompile(`#otp=([A-Za-z0-9_-]{43})&`).FindStringSubmatch(lines[len(lines)-1])
	if m == nil {
		t.Fatalf("opened addresses: %q", lines)
	}
	resp, body, err := e.call(http.MethodPost, "/api/admin/session", `{"otp":"`+m[1]+`"}`, "")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login with the code: %v %v %s", err, resp, body)
	}
	var s struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(body, &s) != nil || s.Token == "" {
		t.Fatalf("session: %s", body)
	}
	return s.Token
}

// adminAs — запрос к /api/admin/* с Bearer bearer; hdr — пары имя, значение.
func (e *e2eHost) adminAs(t *testing.T, bearer, method, path, body string, hdr ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if body != "" {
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

// modelsETag — ETag текущего GET /api/admin/models.
func (e *e2eHost) modelsETag(t *testing.T) string {
	t.Helper()
	resp, body := e.admin(t, http.MethodGet, "/api/admin/models", "")
	adminObject(t, resp, body, http.StatusOK)
	return resp.Header.Get("ETag")
}

// restart — TerminateProcess хоста и запуск нового с тем же locallm.yaml и models.yaml (файлы не переписываются).
func (e *e2eHost) restart(t *testing.T, env ...string) *e2eHost {
	t.Helper()
	if err := e.p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	e.p.waitExit(t, 20*time.Second)
	n := &e2eHost{p: startHost(t, []string{"--config", filepath.Join(e.dir, "locallm.yaml")}, env...), dir: e.dir, base: e.base, key: e.key}
	schedtest.Eventually(t, 20*time.Second, func() bool {
		if n.p.exited() {
			return true
		}
		resp, _, err := n.call(http.MethodGet, "/health", "", "")
		return err == nil && resp.StatusCode == http.StatusOK
	})
	if n.p.exited() {
		t.Fatalf("locallm-host exited with code %d after restart; output:\n%s", n.p.code, n.p.out.String())
	}
	return n
}

// fakeLlama — папка dir с fakeupstream.exe под именем llama-server.exe.
func fakeLlama(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(testutil.BuildFakeUpstream(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server.exe"), data, 0o755); err != nil {
		t.Fatal(err)
	}
}

type launchRecord struct {
	Exe  string   `json:"exe"`
	Cwd  string   `json:"cwd"`
	Args []string `json:"args"`
}

// records — строки файла записи запусков (п. 14 F2); файла нет — nil.
func records(t *testing.T, path string) []launchRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []launchRecord
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r launchRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// wantDetail — 422 config_invalid, среди details есть поле field (и, если message не пусто, с этим текстом).
func wantDetail(t *testing.T, resp *http.Response, body []byte, field, message string) {
	t.Helper()
	v := adminObject(t, resp, body, http.StatusUnprocessableEntity)
	e, _ := v["error"].(map[string]any)
	if e["code"] != "config_invalid" {
		t.Fatalf("error %v", v)
	}
	details, _ := e["details"].([]any)
	for _, d := range details {
		dd := d.(map[string]any)
		if dd["field"] == field && (message == "" || dd["message"] == message) {
			return
		}
	}
	t.Fatalf("no detail %s %q: %s", field, message, body)
}

// AC43 через работающий хост: без llama.server_exe хост стартует и без файла моделей, и с пустым models.yaml версии 1.
func TestE2EStartWithoutServerExe(t *testing.T) {
	for name, c := range map[string]testConf{
		"no models file":   {NoServerExe: true, ModelsMode: "absent"},
		"empty version 1":  {NoServerExe: true, ModelsText: "version: 1\n"},
		"empty version 1b": {NoServerExe: true, ModelsText: "version: 1\nmodels: {}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			e := startServingWith(t, c)
			if text := readFile(t, filepath.Join(e.dir, "locallm.yaml")); strings.Contains(text, "server_exe") {
				t.Fatalf("locallm.yaml has server_exe:\n%s", text)
			}
			if ids := e.modelIDs(t); len(ids) != 0 {
				t.Fatalf("/v1/models ids %q", ids)
			}
			if st, model, _ := e.status(t); st != "empty" || model != "" {
				t.Fatalf("state %q model %q", st, model)
			}
		})
	}
}

// K3 и AC43 через работающий хост: пустой models.yaml версии 1 без llama.server_exe; первое сохранение пишет версию 2.
func TestE2EEmptyV1FirstSaveWritesV2(t *testing.T) {
	t.Run("new runtime and model", func(t *testing.T) {
		urls := filepath.Join(t.TempDir(), "urls.txt")
		e := startServingWith(t, testConf{NoServerExe: true, ModelsText: "version: 1\n"}, "LOCALLM_E2E_OPENURL="+urls)
		file := filepath.Join(e.dir, "models.yaml")
		before := readFile(t, file)
		mdir := t.TempDir()
		testutil.StubFile(t, filepath.Join(mdir, "m.gguf"))
		model := map[string]any{"id": "m", "path": filepath.Join(mdir, "m.gguf"), "args": []string{"--chunks", "4"}}
		// (1) форма v2 без runtime у модели: 422 models[0].runtime, файл прежний.
		etag := e.modelsETag(t)
		resp, body := e.admin(t, http.MethodPut, "/api/admin/models", mustJSON(t, map[string]any{"models": []any{model}}), "If-Match", etag)
		wantDetail(t, resp, body, "models[0].runtime", "runtime is required")
		if readFile(t, file) != before || e.modelsETag(t) != etag {
			t.Fatal("models.yaml changed")
		}
		if d, errs := config.ParseModels([]byte(before)); errs != nil || d.Version != 1 {
			t.Fatalf("file %+v %v", d, errs)
		}
		// (2) сессия с ПК: новый рантайм n и модель m — 200, файл версии 2 только с рантаймом n.
		llama := filepath.Join(t.TempDir(), "llama")
		fakeLlama(t, llama)
		model["runtime"] = "n"
		doc := map[string]any{"runtimes": []any{map[string]any{"id": "n", "kind": "llama", "dir": llama, "models_dirs": []string{mdir}, "default_args": []string{}}},
			"models": []any{model}}
		resp, body = e.adminAs(t, e.localToken(t, urls), http.MethodPut, "/api/admin/models", mustJSON(t, doc), "If-Match", etag)
		adminObject(t, resp, body, http.StatusOK)
		d, errs := config.ParseModels([]byte(readFile(t, file)))
		if errs != nil || d.Version != 2 || len(d.Runtimes) != 1 || d.Runtimes[0].ID != "n" || d.Runtimes[0].Kind != "llama" ||
			!strings.EqualFold(d.Runtimes[0].Dir, llama) || len(d.Models) != 1 || d.Models[0].Runtime != "n" {
			t.Fatalf("file %+v %v", d, errs)
		}
		// (3) «Применить файл».
		resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)
		// (4) перезапуск: модель в GET /api/admin/models и /v1/models.
		e = e.restart(t)
		if out := e.p.out.String(); !strings.Contains(out, `msg="runtime available" runtime=n kind=llama`) {
			t.Fatalf("start log:\n%s", out)
		}
		resp, body = e.admin(t, http.MethodGet, "/api/admin/models", "")
		v := adminObject(t, resp, body, http.StatusOK)
		models, _ := v["models"].([]any)
		if len(models) != 1 {
			t.Fatalf("models %v", v["models"])
		}
		m := models[0].(map[string]any)
		if m["id"] != "m" || m["runtime"] != "n" || m["path"] != filepath.Join(mdir, "m.gguf") || !reflect.DeepEqual(m["args"], []any{"--chunks", "4"}) {
			t.Fatalf("model %v", m)
		}
		rts, _ := v["runtimes"].([]any) // элемент целиком (§10.2) — TestH19ModelsView; здесь — id и kind
		if len(rts) != 1 || rts[0].(map[string]any)["id"] != "n" || rts[0].(map[string]any)["kind"] != "llama" {
			t.Fatalf("runtimes %v", v["runtimes"])
		}
		if ids := e.modelIDs(t); !slices.Equal(ids, []string{"m"}) {
			t.Fatalf("/v1/models ids %q", ids)
		}
	})
	t.Run("empty save", func(t *testing.T) {
		e := startServingWith(t, testConf{NoServerExe: true, ModelsText: "version: 1\n"})
		file := filepath.Join(e.dir, "models.yaml")
		resp, body := e.admin(t, http.MethodPut, "/api/admin/models", `{"runtimes": [], "models": []}`, "If-Match", e.modelsETag(t))
		adminObject(t, resp, body, http.StatusOK)
		text := readFile(t, file)
		d, errs := config.ParseModels([]byte(text))
		if errs != nil || d.Version != 2 || d.Runtimes != nil || d.Models != nil || !strings.Contains(text, "\nruntimes: {}") {
			t.Fatalf("file %+v %v:\n%s", d, errs, text)
		}
		e = e.restart(t)
		resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		adminObject(t, resp, body, http.StatusOK)
		if ids := e.modelIDs(t); len(ids) != 0 {
			t.Fatalf("/v1/models ids %q", ids)
		}
	})
}

// Граница ПР7 и ПР11: программа нового рантайма запускается только после PV10.
func TestE2ENewLlamaRuntimeLaunch(t *testing.T) {
	urls := filepath.Join(t.TempDir(), "urls.txt")
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	e := startServingWith(t, testConf{NoServerExe: true, ModelsText: "version: 1\n"},
		"LOCALLM_E2E_OPENURL="+urls, "LOCALLM_FAKE_RECORD="+rec)
	file := filepath.Join(e.dir, "models.yaml")
	models := filepath.Join(e.dir, "models")
	token := e.localToken(t, urls)
	doc := func(dir string) string {
		return mustJSON(t, map[string]any{
			"runtimes": []any{map[string]any{"id": "n", "kind": "llama", "dir": dir, "models_dirs": []string{models}, "default_args": []string{}}},
			"models":   []any{map[string]any{"id": "m", "runtime": "n", "path": filepath.Join(models, "a.gguf"), "args": []string{"--chunks", "6"}}},
		})
	}
	before, etag := readFile(t, file), e.modelsETag(t)
	for _, bad := range []string{filepath.Join(t.TempDir(), "missing"), `%TEMP%\llama`, `\\localhost\locallm-test-none\llama`} {
		resp, body := e.adminAs(t, token, http.MethodPut, "/api/admin/models", doc(bad), "If-Match", etag)
		wantDetail(t, resp, body, "runtimes.n.dir", "")
		if readFile(t, file) != before || e.modelsETag(t) != etag {
			t.Fatalf("%s: models.yaml changed", bad)
		}
		resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"m"}`, e.key)
		if err != nil || resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"model_not_found"`) {
			t.Fatalf("%s: swap %v %v %s", bad, err, resp, body)
		}
		if r := records(t, rec); r != nil {
			t.Fatalf("%s: launches %+v", bad, r)
		}
	}
	llama := filepath.Join(t.TempDir(), "llama")
	fakeLlama(t, llama)
	resp, body := e.adminAs(t, token, http.MethodPut, "/api/admin/models", doc(llama), "If-Match", etag)
	adminObject(t, resp, body, http.StatusOK)
	resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"m"}`, e.key)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"state":"ready"`) {
		t.Fatalf("swap: %v %v %s", err, resp, body)
	}
	r := records(t, rec)
	if len(r) != 1 || r[0].Exe != filepath.Join(llama, "llama-server.exe") || r[0].Cwd != llama {
		t.Fatalf("launches %+v, want exe %s cwd %s", r, filepath.Join(llama, "llama-server.exe"), llama)
	}
	if n := e.completionTokens(t, "m"); n != 6 {
		t.Fatalf("model m answered with %d tokens, want 6", n)
	}
}

// D8, §5.2: модель рантайма, недоступного при сборке каталога, не запускается до «Применить файл».
func TestE2EUnavailableRuntimeRefusedUntilReload(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	e := startServingWith(t, testConf{NoServerExe: true, ModelsText: "version: 2\nruntimes:\n  llama:\n    kind: llama\n" +
		"    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\nmodels:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n"},
		"LOCALLM_FAKE_RECORD="+rec)
	if ids := e.modelIDs(t); !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("/v1/models ids %q", ids)
	}
	if out := e.p.out.String(); !strings.Contains(out, `msg="runtime unavailable" runtime=llama kind=llama`) {
		t.Fatalf("start log:\n%s", out)
	}
	llama := filepath.Join(e.dir, "llama")
	fakeLlama(t, llama)
	want := `runtime_unavailable: runtime "llama" was not available when the models were applied; apply the models file again`
	resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"a"}`, e.key)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"model_load_failed"`) ||
		!strings.Contains(string(body), mustJSON(t, want)[1:len(mustJSON(t, want))-1]) {
		t.Fatalf("swap before reload: %v %v %s", err, resp, body)
	}
	resp, body, err = e.call(http.MethodGet, "/api/status", "", e.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/status: %v %v %s", err, resp, body)
	}
	var st struct {
		Failed []struct {
			Model   string `json:"model"`
			Message string `json:"message"`
		} `json:"failed"`
	}
	if json.Unmarshal(body, &st) != nil || len(st.Failed) != 1 || st.Failed[0].Model != "a" || st.Failed[0].Message != want {
		t.Fatalf("/api/status failed: %s", body)
	}
	if r := records(t, rec); r != nil {
		t.Fatalf("launches %+v", r)
	}
	resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
	adminObject(t, resp, body, http.StatusOK)
	resp, body, err = e.call(http.MethodPost, "/api/swap", `{"model":"a"}`, e.key)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"state":"ready"`) {
		t.Fatalf("swap after reload: %v %v %s", err, resp, body)
	}
	r := records(t, rec)
	if len(r) != 1 || r[0].Exe != filepath.Join(llama, "llama-server.exe") || r[0].Cwd != llama {
		t.Fatalf("launches %+v", r)
	}
}
