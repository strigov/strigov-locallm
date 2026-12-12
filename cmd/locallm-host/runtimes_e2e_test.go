package main

import (
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// keySession — сессия по ключу администратора (не с ПК).
func (e *e2eHost) keySession(t *testing.T) string {
	t.Helper()
	resp, body, err := e.call(http.MethodPost, "/api/admin/session", `{"admin_key":"`+e.adminKey(t)+`"}`, "")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("session: %v %v %s", err, resp, body)
	}
	var s struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(body, &s) != nil || s.Token == "" {
		t.Fatalf("session %s", body)
	}
	return s.Token
}

// putAs — PUT /api/admin/models с Bearer bearer и If-Match текущего ETag.
func (e *e2eHost) putAs(t *testing.T, bearer string, doc any) (*http.Response, []byte) {
	t.Helper()
	return e.adminAs(t, bearer, http.MethodPut, "/api/admin/models", mustJSON(t, doc), "If-Match", e.modelsETag(t))
}

// wantError — ответ со статусом status и error.code code.
func wantError(t *testing.T, resp *http.Response, body []byte, status int, code string) {
	t.Helper()
	v := adminObject(t, resp, body, status)
	if e, _ := v["error"].(map[string]any); e["code"] != code {
		t.Fatalf("error %s, want %d %s", body, status, code)
	}
}

// alive — хост, запущенный тестом, жив, и его PID прежний (H32 (г), AC1).
func (e *e2eHost) alive(t *testing.T, pid int) {
	t.Helper()
	if e.p.exited() || e.p.cmd.Process.Pid != pid || !testutil.ProcessAlive(pid) {
		t.Fatalf("host %d: exited %v, pid %d", pid, e.p.exited(), e.p.cmd.Process.Pid)
	}
	if resp, _, err := e.call(http.MethodGet, "/health", "", ""); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/health: %v %v", err, resp)
	}
}

// scanPaths — пути файлов .gguf GET /api/admin/scan?runtime=id (без t: вызывается и из горутин).
func (e *e2eHost) scanPaths(key, id string) ([]string, error) {
	req, err := http.NewRequest(http.MethodGet, e.base+"/api/admin/scan?runtime="+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := e2eClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var v struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &v) != nil {
		return nil, fmt.Errorf("scan %s: %d %s", id, resp.StatusCode, body)
	}
	var out []string
	for _, f := range v.Files {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out, nil
}

// llamaRT — рантайм llama в теле PUT.
func llamaRT(id, dir string, roots ...string) map[string]any {
	return map[string]any{"id": id, "kind": "llama", "dir": dir, "models_dirs": roots, "default_args": []string{}}
}

func model(id, rt, path string, args ...string) map[string]any {
	if args == nil {
		args = []string{}
	}
	return map[string]any{"id": id, "runtime": rt, "path": path, "args": args}
}

// H31 (б), (в); AC7, AC5: PUT только с models к документу версии 2 — раздел runtimes в файле прежний, привязки прежние,
// новая модель без runtime — 422; "runtimes": [] от сессии по ключу — 403, файл прежний.
func TestE2EAdminPutV2FormOnVersion2(t *testing.T) {
	dir := t.TempDir()
	fakeLlama(t, filepath.Join(dir, "llama"))
	testutil.FakeStrata(t, filepath.Join(dir, "strata"))
	rc := testutil.RunConfig(t, filepath.Join(dir, "strata", "install", "strata-s.json"), []string{"--max-context", "8192"}, false)
	e := startServingWith(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
		"  strata-x:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n" +
		"  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n" +
		"  s:\n    runtime: strata-x\n    path: '" + rc + "'\n    args: ['--max-context', '8192']\n"})
	file := filepath.Join(dir, "models.yaml")
	parsed := func() *config.ModelsDoc {
		t.Helper()
		d, errs := config.ParseModels([]byte(readFile(t, file)))
		if errs != nil {
			t.Fatal(errs)
		}
		return d
	}
	before := parsed()
	models := filepath.Join(dir, "models")
	noRT := func(id, path string, args ...string) map[string]any {
		m := model(id, "", path, args...)
		delete(m, "runtime")
		return m
	}
	// (б) тело только с models, ключ как Bearer: args у b меняются, runtimes и привязки прежние.
	resp, body := e.putAs(t, e.adminKey(t), map[string]any{"models": []any{noRT("a", filepath.Join(models, "a.gguf")),
		noRT("b", filepath.Join(models, "b.gguf"), "--chunks", "2"), noRT("s", rc, "--max-context", "8192")}})
	adminObject(t, resp, body, http.StatusOK)
	after := parsed()
	if after.Version != 2 || !reflect.DeepEqual(after.Runtimes, before.Runtimes) {
		t.Fatalf("runtimes %+v, before %+v", after.Runtimes, before.Runtimes)
	}
	bind := map[string]string{}
	for _, m := range after.Models {
		bind[m.ID] = m.Runtime
	}
	if !reflect.DeepEqual(bind, map[string]string{"a": "llama", "b": "llama", "s": "strata-x"}) {
		t.Fatalf("bindings %v", bind)
	}
	text, etag := readFile(t, file), e.modelsETag(t)
	testutil.StubFile(t, filepath.Join(models, "c.gguf"))
	resp, body = e.putAs(t, e.adminKey(t), map[string]any{"models": []any{noRT("a", filepath.Join(models, "a.gguf")),
		noRT("b", filepath.Join(models, "b.gguf")), noRT("c", filepath.Join(models, "c.gguf")), noRT("s", rc, "--max-context", "8192")}})
	wantDetail(t, resp, body, "models[2].runtime", "runtime is required")
	if readFile(t, file) != text || e.modelsETag(t) != etag {
		t.Fatal("models.yaml changed by the refused PUT")
	}
	// (в) "runtimes": [] от сессии по ключу — 403 local_session_required.
	resp, body = e.putAs(t, e.keySession(t), map[string]any{"runtimes": []any{}, "models": []any{}})
	wantError(t, resp, body, http.StatusForbidden, "local_session_required")
	if readFile(t, file) != text || e.modelsETag(t) != etag {
		t.Fatal("models.yaml changed by the refused PUT")
	}
}

// H32 (а)–(г); AC1–AC4: папки моделей рантайма меняются без перезапуска хоста.
func TestE2ERuntimeFoldersWithoutRestart(t *testing.T) {
	urls := filepath.Join(t.TempDir(), "urls.txt")
	dir := t.TempDir()
	llama := filepath.Join(dir, "llama")
	fakeLlama(t, llama)
	e := startServingWith(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n"},
		"LOCALLM_E2E_OPENURL="+urls)
	pid := e.p.cmd.Process.Pid
	r1, r2 := filepath.Join(dir, "models"), t.TempDir()
	n := filepath.Join(r2, "n.gguf")
	testutil.GGUF(t, n, "llama", "model", 4096) // заголовок: пустая заглушка попала бы в errors, а не в files
	inR1 := filepath.Join(r1, "r.gguf")
	testutil.GGUF(t, inR1, "llama", "model", 4096)
	local, key := e.localToken(t, urls), e.keySession(t)
	ab := []any{model("a", "llama", filepath.Join(r1, "a.gguf")), model("b", "llama", filepath.Join(r1, "b.gguf"))}
	file := filepath.Join(dir, "models.yaml")

	// (а) корень R2 добавлен; поиск находит R2\n.gguf; модель n от сессии по ключу — в /v1/models.
	resp, body := e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, r1, r2)}, "models": ab})
	adminObject(t, resp, body, http.StatusOK)
	e.alive(t, pid)
	if got, err := e.scanPaths(e.adminKey(t), "llama"); err != nil || !slices.Contains(got, n) {
		t.Fatalf("scan after adding R2: %q %v", got, err)
	}
	resp, body = e.putAs(t, key, map[string]any{"models": append(slices.Clone(ab), model("n", "llama", n))})
	adminObject(t, resp, body, http.StatusOK)
	if ids := e.modelIDs(t); !slices.Contains(ids, "n") {
		t.Fatalf("/v1/models %q", ids)
	}
	e.alive(t, pid)

	// (б) R2 убирается, пока на него ссылается n: 422 с полем модели n, файл и ETag прежние.
	text, etag := readFile(t, file), e.modelsETag(t)
	resp, body = e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, r1)},
		"models": append(slices.Clone(ab), model("n", "llama", n))})
	wantDetail(t, resp, body, "models[2].path", "")
	if readFile(t, file) != text || e.modelsETag(t) != etag {
		t.Fatal("models.yaml changed by the refused PUT")
	}
	e.alive(t, pid)

	// (в) n удалена, затем R2 убран: в поиске нет файлов R2, новая модель с путём из R2 — 422 path.
	resp, body = e.putAs(t, key, map[string]any{"models": ab})
	adminObject(t, resp, body, http.StatusOK)
	resp, body = e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, r1)}, "models": ab})
	adminObject(t, resp, body, http.StatusOK)
	got, err := e.scanPaths(e.adminKey(t), "llama")
	if err != nil || !slices.Equal(got, []string{inR1}) {
		t.Fatalf("scan after removing R2: %q %v, want only %s", got, err, inR1)
	}
	resp, body = e.putAs(t, key, map[string]any{"models": append(slices.Clone(ab), model("x", "llama", n))})
	wantDetail(t, resp, body, "models[2].path", "")
	e.alive(t, pid)
}

// startRec — строка файла записи: запуск llama (без type) или поддельной Strata ("start").
type startRec struct {
	Type string `json:"type"`
	PID  int    `json:"pid"`
	Exe  string `json:"exe"`
}

// starts — запуски из файла записи rec (недописанный хвост пропускается).
func starts(t *testing.T, rec string) []startRec {
	t.Helper()
	data, err := os.ReadFile(rec)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	end := strings.LastIndexByte(text, '\n')
	var out []startRec
	for _, l := range strings.Split(text[:max(end, 0)], "\n") {
		var r startRec
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		if r.Type == "" || r.Type == "start" {
			out = append(out, r)
		}
	}
	return out
}

// under — путь p внутри папки dir (без учёта регистра).
func under(p, dir string) bool {
	return strings.HasPrefix(strings.ToLower(p), strings.ToLower(dir)+`\`)
}

// H34 (а)–(г); AC8–AC10: описание рантайма — часть имени запуска.
func TestE2ERuntimeSpecInLaunchName(t *testing.T) {
	urls := filepath.Join(t.TempDir(), "urls.txt")
	dir := t.TempDir()
	rec := filepath.Join(dir, "record.jsonl")
	llama := filepath.Join(dir, "llama")
	fakeLlama(t, llama)
	s1 := testutil.FakeStrata(t, filepath.Join(dir, "S1"), testutil.WithFakeStrataExe())
	s2 := testutil.FakeStrata(t, filepath.Join(dir, "S2"), testutil.WithFakeStrataExe())
	rcDir := filepath.Join(dir, "rc")
	rc := testutil.RunConfig(t, filepath.Join(rcDir, "m.json"), []string{"--max-context", "8192"}, false)
	e := startServingWith(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n"},
		"LOCALLM_E2E_OPENURL="+urls, "LOCALLM_FAKE_RECORD="+rec, "LOCALLM_E2E_AFTER_RECONFIGURE=m2")
	h := &strataHost{e2eHost: e, rec: rec}
	hostPID := e.p.cmd.Process.Pid
	local := e.localToken(t, urls)
	strataRT := func(id, d string) map[string]any {
		return map[string]any{"id": id, "kind": "strata", "dir": d, "models_dirs": []string{rcDir}}
	}
	ma := model("a", "llama", filepath.Join(dir, "models", "a.gguf"))
	mm := func(id, rt string) map[string]any { return model(id, rt, rc, "--max-context", "8192") }
	last := func() startRec {
		t.Helper()
		s := starts(t, rec)
		if len(s) == 0 {
			t.Fatal("no launches")
		}
		return s[len(s)-1]
	}

	// (а) один PUT добавляет рантайм s1 и модель m: сразу swap — ready, программа из S1.
	resp, body := e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, filepath.Join(dir, "models")),
		strataRT("s1", s1)}, "models": []any{ma, mm("m", "s1")}})
	adminObject(t, resp, body, http.StatusOK)
	e.alive(t, hostPID)
	resp, body = e.admin(t, http.MethodGet, "/api/admin/models", "")
	mv := adminObject(t, resp, body, http.StatusOK)
	foundS1 := false
	for _, r := range mv["runtimes"].([]any) {
		rm := r.(map[string]any)
		if rm["id"] == "s1" {
			foundS1 = true
			if rm["available"] != true || rm["kind"] != "strata" {
				t.Fatalf("(а) runtime s1 = %v, want available=true kind=strata", rm)
			}
		}
	}
	if !foundS1 {
		t.Fatalf("(а) runtime s1 missing from GET /api/admin/models: %s", body)
	}
	h.swap(t, "m")
	if l := last(); l.Type != "start" || !under(l.Exe, s1) {
		t.Fatalf("(а) launch %+v, want a program from %s", l, s1)
	}

	// (б) шов между шагами 8 и 9 загружает новую m2 рантайма s2, пока live прежний: программа из S2.
	resp, body = e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, filepath.Join(dir, "models")),
		strataRT("s1", s1), strataRT("s2", s2)}, "models": []any{ma, mm("m", "s1"), mm("m2", "s2")}})
	adminObject(t, resp, body, http.StatusOK)
	// шов держит PUT до готовности процесса (Q11): к ответу PUT программа уже запущена и записала свой путь — старт
	// прошёл между шагами 8 и 9, пока live был прежним.
	if model, _, status := h.adminState(t, "m2"); model != "m2" || status != "loaded" {
		t.Fatalf("(б) right after PUT: model %q, status of m2 %q", model, status)
	}
	if l := last(); l.Type != "start" || !under(l.Exe, s2) {
		t.Fatalf("(б) launch %+v, want a program from %s", l, s2)
	}

	// (в) dir у s1 меняется на S2 при загруженной m: restart_required [m], PID и программа прежние; restart — из S2.
	h.swap(t, "m")
	_, pidM, _ := h.adminState(t, "m")
	n := len(starts(t, rec))
	// у двух рантаймов одной папки быть не может: s2 и m2 убираются тем же PUT
	resp, body = e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, filepath.Join(dir, "models")),
		strataRT("s1", s2)}, "models": []any{ma, mm("m", "s1")}})
	if v := adminObject(t, resp, body, http.StatusOK); !reflect.DeepEqual(v["restart_required"], []any{"m"}) {
		t.Fatalf("(в) PUT %s", body)
	}
	if model, pid, status := h.adminState(t, "m"); model != "m" || pid != pidM || status != "loaded" || len(starts(t, rec)) != n {
		t.Fatalf("(в) state %q %d %q, launches %d → %d", model, pid, status, n, len(starts(t, rec)))
	}
	resp, body = e.admin(t, http.MethodPost, "/api/admin/restart", `{"model":"m"}`)
	adminObject(t, resp, body, http.StatusAccepted)
	schedtest.Eventually(t, 20*time.Second, func() bool {
		model, pid, status := h.adminState(t, "m")
		return model == "m" && status == "loaded" && pid != 0 && pid != pidM
	})
	if l := last(); l.Type != "start" || !under(l.Exe, s2) {
		t.Fatalf("(в) launch after restart %+v, want a program from %s", l, s2)
	}

	// (г) models.yaml только для чтения: PUT с dir обратно на S1 — 500 config_write_failed, файл прежний; пересадка
	// на a и обратно на m — программа из S2.
	file := filepath.Join(dir, "models.yaml")
	text := readFile(t, file)
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(file, 0o644) })
	resp, body = e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("llama", llama, filepath.Join(dir, "models")),
		strataRT("s1", s1)}, "models": []any{ma, mm("m", "s1")}})
	wantError(t, resp, body, http.StatusInternalServerError, "config_write_failed")
	if readFile(t, file) != text {
		t.Fatal("(г) models.yaml changed")
	}
	h.swap(t, "a")
	h.swap(t, "m")
	if l := last(); l.Type != "start" || !under(l.Exe, s2) {
		t.Fatalf("(г) launch %+v, want a program from %s", l, s2)
	}
}

// H30, AC12: модель недоступного рантайма не загружается и после возвращения папки — до «Применить файл»; затем
// сохранённый отказ живёт до failed_ttl, а явная загрузка снимает его.
func TestE2EUnavailableRuntimeLoad(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	e := startServingWith(t, testConf{NoServerExe: true, ModelsText: "version: 2\nruntimes:\n  llama:\n    kind: llama\n" +
		"    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\nmodels:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n"},
		"LOCALLM_FAKE_RECORD="+rec)
	h := &strataHost{e2eHost: e}
	want := `runtime_unavailable: runtime \"llama\" was not available when the models were applied; apply the models file again`
	swapRefused := func(what, want string) {
		t.Helper()
		resp, body, err := e.call(http.MethodPost, "/api/swap", `{"model":"a"}`, e.key)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"model_load_failed"`) ||
			!strings.Contains(string(body), want) {
			t.Fatalf("%s: swap %v %v %s", what, err, resp, body)
		}
		if _, _, status := h.adminState(t, "a"); status != "failed" {
			t.Fatalf("%s: status of a %q", what, status)
		}
	}
	swapRefused("folder missing", `runtime_unavailable: runtime \"llama\" is not available: folder does not exist`)
	fakeLlama(t, filepath.Join(e.dir, "llama"))
	swapRefused("folder back before reload", want)
	resp, body := e.admin(t, http.MethodGet, "/api/admin/models", "")
	v := adminObject(t, resp, body, http.StatusOK)
	rts, _ := v["runtimes"].([]any)
	if len(rts) != 1 {
		t.Fatalf("runtimes %v", v["runtimes"])
	}
	if r := rts[0].(map[string]any); r["id"] != "llama" || r["available"] != true || r["stale"] != true {
		t.Fatalf("runtime %v, want available true, stale true", r)
	}
	resp, body = e.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
	adminObject(t, resp, body, http.StatusOK)
	chat := `{"model":"a","messages":[{"role":"user","content":"hi"}]}`
	resp, raw, err := e.call(http.MethodPost, "/v1/chat/completions", chat, e.key)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"model_load_failed"`) {
		t.Fatalf("client request before the explicit load: %v %v %s", err, resp, raw)
	}
	if r := records(t, rec); r != nil {
		t.Fatalf("launches before the explicit load %+v", r)
	}
	h.swap(t, "a")
	resp, raw, err = e.call(http.MethodPost, "/v1/chat/completions", chat, e.key)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("client request after swap: %v %v %s", err, resp, raw)
	}
	if r := records(t, rec); len(r) != 1 || !under(r[0].Exe, filepath.Join(e.dir, "llama")) {
		t.Fatalf("launches %+v", r)
	}
}

// G1 сквозной, AC32: одновременные поиски по рантаймам с разными папками — у каждого ответа свои файлы; поиск сразу
// после PUT, сменившего корни, — файлы только новых корней. Запросы отправляются одновременно, но перекрытие самих
// обходов здесь не гарантировано (обход 20 файлов короче сетевого пути); его держит на шве чтения модульный
// TestG1OverlappingScans (internal/gguf).
func TestE2EScanPerRuntime(t *testing.T) {
	urls := filepath.Join(t.TempDir(), "urls.txt")
	dir := t.TempDir()
	llama, llamaB := filepath.Join(dir, "llama"), filepath.Join(dir, "llama-b")
	fakeLlama(t, llama)
	fakeLlama(t, llamaB) // у двух рантаймов одной папки быть не может
	ra, rb, rc := filepath.Join(dir, "RA"), filepath.Join(dir, "RB"), filepath.Join(dir, "RC")
	var wantA, wantB, wantC []string
	for i := range 20 {
		for _, x := range []struct {
			root string
			want *[]string
		}{{ra, &wantA}, {rb, &wantB}, {rc, &wantC}} {
			p := filepath.Join(x.root, fmt.Sprintf("m%02d.gguf", i))
			testutil.GGUF(t, p, "llama", "model", 4096)
			*x.want = append(*x.want, p)
		}
	}
	e := startServingWith(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  a:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{dir}\\RA']\n    default_args: []\n" +
		"  b:\n    kind: llama\n    dir: '{dir}\\llama-b'\n    models_dirs: ['{dir}\\RB']\n    default_args: []\nmodels: {}\n"},
		"LOCALLM_E2E_OPENURL="+urls)
	key := e.adminKey(t)
	for round := range 5 {
		var wg sync.WaitGroup
		got := make([][]string, 2)
		errs := make([]error, 2)
		for i, id := range []string{"a", "b"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i], errs[i] = e.scanPaths(key, id)
			}()
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil || !slices.Equal(got[0], wantA) || !slices.Equal(got[1], wantB) {
			t.Fatalf("round %d: a %q %v; b %q %v", round, got[0], errs[0], got[1], errs[1])
		}
	}
	local := e.localToken(t, urls)
	done := make(chan error, 1)
	go func() { // поиск по прежним корням отправлен вместе с PUT, меняющим корни рантайма a (перекрытие не гарантировано)
		_, err := e.scanPaths(key, "a")
		done <- err
	}()
	resp, body := e.putAs(t, local, map[string]any{"runtimes": []any{llamaRT("a", llama, rc), llamaRT("b", llamaB, rb)}, "models": []any{}})
	adminObject(t, resp, body, http.StatusOK)
	if got, err := e.scanPaths(key, "a"); err != nil || !slices.Equal(got, wantC) {
		t.Fatalf("scan after PUT: %q %v, want %q", got, err, wantC)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
