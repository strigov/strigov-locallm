package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/fakeupstream"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
	"golang.org/x/sys/windows"
)

// strataHost — хост с models.yaml версии 2: рантайм llama (fakeupstream.exe под именем llama-server.exe) с моделью a и
// рантайм strata (поддельная установка, fakeupstream.exe под именем python.exe) с моделью s. Файл записи rec — запуски
// обоих видов, запросы к поддельной Strata; req — запросы POST к процессам llama.
type strataHost struct {
	*e2eHost
	rec, req string
	port     int // llama.port: порт процесса рантайма
}

func startStrataHost(t *testing.T, env ...string) *strataHost {
	t.Helper()
	dir := t.TempDir()
	fakeLlama(t, filepath.Join(dir, "llama"))
	rc := map[string]any{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "m",
		"args": []string{"--max-context", "8192"}}
	testutil.FakeStrata(t, filepath.Join(dir, "strata"), testutil.WithFakeStrataExe(), testutil.WithFakeStrataRunConfig("strata-s.json", rc))
	h := &strataHost{rec: filepath.Join(dir, "record.jsonl"), req: filepath.Join(dir, "requests.jsonl"), port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{Dir: dir, Port: h.port, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '{dir}\\llama'\n    models_dirs: ['{models}']\n    default_args: []\n" +
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n" +
		"  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n" +
		"  s:\n    runtime: st\n    path: '{dir}\\strata\\install\\strata-s.json'\n    args: ['--max-context', '8192']\n"},
		append([]string{fakeupstream.RecordEnv + "=" + h.rec, fakeupstream.RequestsEnv + "=" + h.req}, env...)...)
	// Процессы рантаймов — в job запуска внутри job хоста (KILL_ON_JOB_CLOSE): уборка startHost завершает хост, и ядро
	// завершает их вместе с ним (TestE2EStrataTreeDiesWithHost); завершения по PID из записи нет — PID завершённого
	// поколения Windows может выдать чужому процессу.
	return h
}

// recLine — строка файла записи: запуск llama (без type), запуск ("start") или запрос ("request") поддельной Strata,
// запрос к процессу llama (файл req).
type recLine struct {
	Type      string   `json:"type"`
	PID       int      `json:"pid"`
	EnginePID int      `json:"engine_pid"`
	Args      []string `json:"args"`
	Method    string   `json:"method"`
	Path      string   `json:"path"`
	Body      string   `json:"body"`
}

func (h *strataHost) lines(t *testing.T, path string) []recLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []recLine
	text := string(data)
	end := strings.LastIndexByte(text, '\n')
	if end < 0 {
		return nil
	}
	for _, l := range strings.Split(text[:end], "\n") { // файл дописывает другой процесс: недописанный хвост пропускается
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		var r recLine
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		out = append(out, r)
	}
	return out
}

// strataStarts — запуски поддельной Strata; llamaStarts — запуски процессов llama.
func (h *strataHost) strataStarts(t *testing.T) []recLine {
	t.Helper()
	var out []recLine
	for _, l := range h.lines(t, h.rec) {
		if l.Type == "start" {
			out = append(out, l)
		}
	}
	return out
}

func (h *strataHost) llamaStarts(t *testing.T) []recLine {
	t.Helper()
	var out []recLine
	for _, l := range h.lines(t, h.rec) {
		if l.Type == "" {
			out = append(out, l)
		}
	}
	return out
}

// strataPosts — пути запросов POST, полученных поддельной Strata.
func (h *strataHost) strataPosts(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, l := range h.lines(t, h.rec) {
		if l.Type == "request" && l.Method == http.MethodPost {
			out = append(out, l.Path)
		}
	}
	return out
}

// llamaPosts — пути запросов POST, полученных процессом llama с PID pid после строки offset.
// Разные поколения могут получить один PID, поэтому отсчитываем запросы от запуска.
func (h *strataHost) llamaPosts(t *testing.T, pid, offset int) []string {
	t.Helper()
	var out []string
	for _, l := range h.lines(t, h.req)[offset:] {
		if l.PID == pid {
			out = append(out, l.Path)
		}
	}
	return out
}

func (h *strataHost) swap(t *testing.T, model string) {
	t.Helper()
	resp, body, err := h.call(http.MethodPost, "/api/swap", `{"model":"`+model+`"}`, h.key)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"state":"ready"`) {
		t.Fatalf("swap %s: %v %v %s\n%s", model, err, resp, body, h.p.out.String())
	}
}

// post — POST path с телом {"model": model}.
func (h *strataHost) post(t *testing.T, path, model string) (int, string) {
	t.Helper()
	resp, body, err := h.call(http.MethodPost, path, `{"model":"`+model+`"}`, h.key)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// strataLoaded — GET /health поддельной Strata: "loaded".
func (h *strataHost) strataLoaded(t *testing.T) bool {
	t.Helper()
	resp, err := e2eClient.Get(fmt.Sprintf("http://127.0.0.1:%d/health", h.port))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v struct {
		Loaded bool `json:"loaded"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v.Loaded
}

// adminState — GET /api/admin/state: модель, PID и статус модели id.
func (h *strataHost) adminState(t *testing.T, id string) (model string, pid int, status string) {
	t.Helper()
	resp, body := h.admin(t, http.MethodGet, "/api/admin/state", "")
	v := adminObject(t, resp, body, http.StatusOK)
	model, _ = v["model"].(string)
	p, _ := v["pid"].(float64)
	models, _ := v["models"].([]any)
	for _, m := range models {
		if mm := m.(map[string]any); mm["id"] == id {
			status, _ = mm["status"].(string)
		}
	}
	return model, int(p), status
}

// Отслеживаем объекты процессов с момента загрузки. Если открывать их по PID только
// после перезапуска, Windows уже может выдать этот номер следующему процессу.
func trackProcesses(t *testing.T, pids ...int) func(string) {
	t.Helper()
	handles := make([]windows.Handle, len(pids))
	for i, pid := range pids {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if err != nil {
			t.Fatalf("open process %d: %v", pid, err)
		}
		t.Cleanup(func() { windows.CloseHandle(h) })
		if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("process %d already exited or wait failed: %d %v", pid, ev, err)
		}
		handles[i] = h
	}
	return func(what string) {
		t.Helper()
		for i, h := range handles {
			if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != windows.WAIT_OBJECT_0 {
				t.Fatalf("%s: process %d has not exited: %d %v", what, pids[i], ev, err)
			}
		}
	}
}

// J7 (г), AC18: поддельный рантайм выходит сам, выход дерева не подтверждается — следующая загрузка процесса не
// создаёт, хост выходит с кодом 7.
func TestE2ETreeUnconfirmedExits7(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	e := startServingWith(t, testConf{DefaultModel: "a", ModelArgs: map[string][]string{"a": {"--crash-after", "2s"}}},
		"LOCALLM_E2E_FAULT=tree", fakeupstream.RecordEnv+"="+rec)
	e.waitReady(t, "a") // процесс a завершается вместе с хостом (job хоста, KILL_ON_JOB_CLOSE)
	schedtest.Eventually(t, 30*time.Second, func() bool { return strings.Contains(e.p.out.String(), `msg="backend tree did not exit"`) })
	if n := len(records(t, rec)); n != 1 {
		t.Fatalf("launches %d, want 1", n)
	}
	go func() { _, _, _ = e.call(http.MethodPost, "/api/swap", `{"model":"b"}`, e.key) }() // ответа не будет: хост выходит
	if code := e.p.waitExit(t, 30*time.Second); code != 7 {
		t.Fatalf("exit code %d, want 7; output:\n%s", code, e.p.out.String())
	}
	if n := len(records(t, rec)); n != 1 {
		t.Fatalf("launches %d after the next load, want 1", n)
	}
	if out := e.p.out.String(); !strings.Contains(out, `msg="backend tree did not exit" model=a gen=1 active=1`) ||
		!strings.Contains(out, "exit_code=7") {
		t.Fatalf("output:\n%s", out)
	}
}

// Переработанный AC26 (автоматическая часть): taskkill /f хоста при загруженной модели Strata — через 5 с нет ни
// сервера, ни «движка».
func TestE2EStrataTreeDiesWithHost(t *testing.T) {
	h := startStrataHost(t)
	h.swap(t, "s")
	st := h.strataStarts(t)
	if len(st) != 1 || st[0].PID == 0 || st[0].EnginePID == 0 || !testutil.ProcessAlive(st[0].PID) || !testutil.ProcessAlive(st[0].EnginePID) {
		t.Fatalf("strata starts %+v", st)
	}
	if _, model, pid := h.status(t); model != "s" || pid != st[0].PID {
		t.Fatalf("status model %q pid %d, record pid %d", model, pid, st[0].PID)
	}
	gone := trackProcesses(t, st[0].PID, st[0].EnginePID)
	if out, err := testutil.Taskkill(h.p.cmd.Process); err != nil {
		t.Fatalf("taskkill: %v\n%s", err, out)
	}
	h.p.waitExit(t, 10*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for (testutil.ProcessAlive(st[0].PID) || testutil.ProcessAlive(st[0].EnginePID)) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	gone("5 s after taskkill")
}

// Переработанный AC28 (автоматическая часть): два круга «llama → Strata → llama»; каждая пересадка ready, процессы
// прежнего поколения (у Strata — сервер и «движок») завершены.
func TestE2ESwapCirclesLlamaStrata(t *testing.T) {
	h := startStrataHost(t)
	llamaReady := func(t *testing.T, model string) int {
		t.Helper()
		h.swap(t, model)
		ll := h.llamaStarts(t)
		pid := ll[len(ll)-1].PID
		if _, m, p := h.status(t); m != model || p != pid {
			t.Fatalf("status %q %d, want %s with recorded pid %d", m, p, model, pid)
		}
		return pid
	}
	pid := llamaReady(t, "a")
	for circle, models := range [][2]string{{"a", "b"}, {"b", "a"}} { // круг: llama → Strata → llama
		llamaGone := trackProcesses(t, pid)
		h.swap(t, "s")
		llamaGone(fmt.Sprintf("circle %d, %s -> s", circle+1, models[0]))
		st := h.strataStarts(t)
		if len(st) != circle+1 {
			t.Fatalf("circle %d: strata starts %d", circle+1, len(st))
		}
		cur := st[circle]
		if _, m, p := h.status(t); m != "s" || p != cur.PID || !testutil.ProcessAlive(cur.EnginePID) {
			t.Fatalf("circle %d: status %q %d, record %+v", circle+1, m, p, cur)
		}
		strataGone := trackProcesses(t, cur.PID, cur.EnginePID)
		pid = llamaReady(t, models[1])
		strataGone(fmt.Sprintf("circle %d, s -> %s", circle+1, models[1]))
	}
	if n := len(h.llamaStarts(t)); n != 3 {
		t.Fatalf("llama starts %d, want 3", n)
	}
}

// H35 (AC31, AC38, AC44): служебные маршруты Strata недоступны ни по каталогу, ни по виду поколения; после
// перезапуска с рантаймом llama — передаются новому процессу.
func TestE2EStrataRoutes(t *testing.T) {
	h := startStrataHost(t)
	service := []string{"/v1/unload", "/v1/load", "/v1/vram", "/v1/images/generations", "/v1/completions"}
	refused := func(t *testing.T, path string) {
		t.Helper()
		code, body := h.post(t, path, "s")
		if code != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) || !strings.Contains(body, `"no route for POST `+path+`"`) {
			t.Fatalf("POST %s: %d %s", path, code, body)
		}
	}
	h.swap(t, "s")
	_, pidS, _ := h.adminState(t, "s")

	t.Run("AC31", func(t *testing.T) {
		before := h.strataPosts(t)
		for _, p := range service {
			refused(t, p)
		}
		if got := h.strataPosts(t); !slices.Equal(got, before) {
			t.Fatalf("strata received %q", got[len(before):])
		}
		if !h.strataLoaded(t) {
			t.Fatal("strata reports loaded: false")
		}
		if model, pid, status := h.adminState(t, "s"); model != "s" || pid != pidS || status != "loaded" {
			t.Fatalf("state %q %d %q, want s %d loaded", model, pid, status, pidS)
		}
		for _, p := range []string{"/v1/messages/count_tokens", "/v1/responses"} {
			if code, body := h.post(t, p, "s"); code != http.StatusOK {
				t.Fatalf("POST %s: %d %s", p, code, body)
			}
		}
		if got := h.strataPosts(t); !slices.Equal(got[len(before):], []string{"/v1/messages/count_tokens", "/v1/responses"}) {
			t.Fatalf("strata received %q", got[len(before):])
		}
	})
	t.Run("llama passes the same paths", func(t *testing.T) {
		before := h.strataPosts(t)
		paths := append(slices.Clone(service), "/v1/messages/count_tokens", "/v1/responses")
		for _, p := range paths {
			code, body := h.post(t, p, "a")
			if strings.Contains(body, "no route for POST") || code == http.StatusServiceUnavailable {
				t.Fatalf("POST %s with llama model: %d %s", p, code, body)
			}
		}
		_, pidA, _ := h.adminState(t, "a")
		if got := h.llamaPosts(t, pidA, 0); !slices.Equal(got, paths) {
			t.Fatalf("llama process %d received %q, want %q", pidA, got, paths)
		}
		if got := h.strataPosts(t); !slices.Equal(got, before) {
			t.Fatalf("strata received %q", got[len(before):])
		}
		h.swap(t, "s")
		_, pidS, _ = h.adminState(t, "s")
	})
	t.Run("AC38 and AC44", func(t *testing.T) {
		// PUT сессией по ключу: s перепривязана к рантайму llama, модель не перезапускается.
		resp, body, err := h.call(http.MethodPost, "/api/admin/session", `{"admin_key":"`+h.adminKey(t)+`"}`, "")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("session: %v %v %s", err, resp, body)
		}
		var sess struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(body, &sess) != nil || sess.Token == "" {
			t.Fatalf("session %s", body)
		}
		models := filepath.Join(h.dir, "models")
		doc := mustJSON(t, map[string]any{"models": []any{
			map[string]any{"id": "a", "runtime": "llama", "path": filepath.Join(models, "a.gguf")},
			map[string]any{"id": "b", "runtime": "llama", "path": filepath.Join(models, "b.gguf")},
			map[string]any{"id": "s", "runtime": "llama", "path": filepath.Join(models, "b.gguf"), "args": []string{"--chunks", "3"}},
		}})
		resp, body = h.adminAs(t, sess.Token, http.MethodPut, "/api/admin/models", doc, "If-Match", h.modelsETag(t))
		v := adminObject(t, resp, body, http.StatusOK)
		if rr, _ := v["restart_required"].([]any); len(rr) != 1 || rr[0] != "s" {
			t.Fatalf("PUT: %s", body)
		}
		before := h.strataPosts(t)
		for _, p := range []string{"/v1/unload", "/v1/vram"} {
			refused(t, p)
		}
		if got := h.strataPosts(t); !slices.Equal(got, before) {
			t.Fatalf("strata received %q", got[len(before):])
		}
		if !h.strataLoaded(t) {
			t.Fatal("strata reports loaded: false")
		}
		if model, pid, status := h.adminState(t, "s"); model != "s" || pid != pidS || status != "loaded" {
			t.Fatalf("state %q %d %q, want s %d loaded", model, pid, status, pidS)
		}
		code, chat := h.post(t, "/v1/chat/completions", "s")
		if code != http.StatusOK {
			t.Fatalf("chat: %d %s", code, chat)
		}
		reqs := h.lines(t, h.rec)
		last := reqs[len(reqs)-1]
		if last.Type != "request" || last.Path != "/v1/chat/completions" || !strings.Contains(last.Body, `"model":"s"`) {
			t.Fatalf("strata received %+v", last)
		}

		// AC44: перезапуск — новый процесс llama; служебный /v1/unload передаётся ему, Strata запросов не получает.
		st := h.strataStarts(t)
		gone := trackProcesses(t, st[len(st)-1].PID, st[len(st)-1].EnginePID)
		offset := len(h.lines(t, h.req))
		resp, body = h.admin(t, http.MethodPost, "/api/admin/restart", `{"model":"s"}`)
		adminObject(t, resp, body, http.StatusAccepted)
		var pidNew int
		schedtest.Eventually(t, 20*time.Second, func() bool {
			model, pid, status := h.adminState(t, "s")
			pidNew = pid
			return model == "s" && status == "loaded" && pid != 0 && pid != pidS
		})
		gone("after restart")
		ll := h.llamaStarts(t)
		if last := ll[len(ll)-1]; last.PID != pidNew || slices.Contains(last.Args, "strata") || !slices.Contains(last.Args, "--chunks") {
			t.Fatalf("new process %d: last llama start %+v", pidNew, last)
		}
		before = h.strataPosts(t)
		if code, body := h.post(t, "/v1/unload", "s"); strings.Contains(body, "no route for POST") {
			t.Fatalf("/v1/unload after restart: %d %s", code, body)
		}
		if got := h.llamaPosts(t, pidNew, offset); !slices.Equal(got, []string{"/v1/unload"}) {
			t.Fatalf("new llama process received %q", got)
		}
		if got := h.strataPosts(t); !slices.Equal(got, before) {
			t.Fatalf("strata received %q", got[len(before):])
		}
	})
}
