package fakeupstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

func writeDerivedJSON(t *testing.T, obj map[string]any) string {
	t.Helper()
	b, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// startStrataProcess запускает процесс приостановленным (CREATE_SUSPENDED), помещает его в Job Object,
// проверяет назначение в job и возобновляет поток только после успеха (Q8).
func startStrataProcess(t *testing.T, exe string, args []string, dir string, env []string, port int) (*exec.Cmd, string, windows.Handle) {
	t.Helper()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		t.Fatal(err)
	}

	cmd := exec.Command(exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED,
	}
	var out syncBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		t.Fatal(err)
	}
	failSuspended := func(msg string, err error) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = windows.CloseHandle(job)
		t.Fatalf("%s: %v", msg, err)
	}
	// Дескриптор процесса — его os.Process (WithHandle), не повторное открытие по PID.
	var assignErr error
	if err := cmd.Process.WithHandle(func(h uintptr) { assignErr = windows.AssignProcessToJobObject(job, windows.Handle(h)) }); err != nil {
		failSuspended("WithHandle", err)
	}
	if assignErr != nil {
		failSuspended("AssignProcessToJobObject", assignErr)
	}

	if err := resumeMainThread(uint32(cmd.Process.Pid)); err != nil {
		failSuspended("resumeMainThread", err)
	}

	t.Cleanup(func() {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		_ = cmd.Wait()
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(baseURL + "/health")
		if err == nil {
			resp.Body.Close()
			return cmd, baseURL, job
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("strata server did not listen in time; output:\n%s", out.String())
	return nil, "", 0
}

func resumeMainThread(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	if err := windows.Thread32First(snap, &te); err != nil {
		return err
	}
	var tids []uint32
	for {
		if te.OwnerProcessID == pid {
			tids = append(tids, te.ThreadID)
		}
		if err := windows.Thread32Next(snap, &te); err != nil {
			break
		}
	}
	if len(tids) != 1 {
		return fmt.Errorf("expected 1 thread in suspended process %d, got %d", pid, len(tids))
	}
	th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, tids[0])
	if err != nil {
		return err
	}
	defer windows.CloseHandle(th)
	if _, err := windows.ResumeThread(th); err != nil {
		return err
	}
	return nil
}

func jobActiveProcesses(t *testing.T, job windows.Handle) uint32 {
	t.Helper()
	var acct struct {
		TotalUserTime             int64
		TotalKernelTime           int64
		ThisPeriodTotalUserTime   int64
		ThisPeriodTotalKernelTime int64
		TotalPageFaultCount       uint32
		TotalProcesses            uint32
		ActiveProcesses           uint32
		TotalTerminatedProcesses  uint32
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&acct)), uint32(unsafe.Sizeof(acct)), nil); err != nil {
		t.Fatal(err)
	}
	return acct.ActiveProcesses
}

func TestStrataModeHealthLoaded(t *testing.T) {
	cfgPath := writeDerivedJSON(t, map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\tok`,
		"model_name": "qwen4",
		"aliases":    []string{"qwen4"},
		"args":       []string{"--max-context", "65536"},
		"fake": map[string]any{
			"loading":         "300ms",
			"health_non_json": 2,
			"health_body":     "warming up",
		},
	})
	c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--host", "127.0.0.1", "--port", "18190", "--parallel", "1"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewStrataServer(c.Strata, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// Первые два ответа — 200 с не-JSON телом.
	for i := range 2 {
		resp, err := http.Get(ts.URL + "/health")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != "warming up" {
			t.Fatalf("health #%d: status=%d body=%q", i+1, resp.StatusCode, b)
		}
	}

	// До истечения loading — 200 с loaded: false.
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	var h1 struct {
		Loaded bool `json:"loaded"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&h1); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || h1.Loaded {
		t.Fatalf("during loading: status=%d loaded=%v", resp.StatusCode, h1.Loaded)
	}

	// После задержки loading — 200 с loaded: true.
	waitFor(t, 2*time.Second, func() bool {
		r, err := http.Get(ts.URL + "/health")
		if err != nil {
			return false
		}
		defer r.Body.Close()
		var h struct {
			Loaded bool `json:"loaded"`
		}
		_ = json.NewDecoder(r.Body).Decode(&h)
		return r.StatusCode == 200 && h.Loaded
	})
}

func TestStrataModeNames(t *testing.T) {
	t.Run("catalog-like name in aliases is accepted", func(t *testing.T) {
		cfgPath := writeDerivedJSON(t, map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "qwen3.8-flash-next-iq3_xxs",
			"aliases":    []string{"qwen3.8-flash-next-iq3"},
			"args":       []string{},
		})
		c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--parallel", "1"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewStrataServer(c.Strata, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		defer ts.Close()

		r, err := http.Get(ts.URL + "/props?model=qwen3.8-flash-next-iq3")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("/props status = %d, want 200", r.StatusCode)
		}

		reqBody := `{"model":"qwen3.8-flash-next-iq3","messages":[{"role":"user","content":"hi"}]}`
		pr, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(pr.Body)
		pr.Body.Close()
		if pr.StatusCode != 200 {
			t.Fatalf("chat status = %d, body = %s", pr.StatusCode, b)
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if out["model"] != "qwen3.8-flash-next-iq3" {
			t.Fatalf("response model = %v", out["model"])
		}
	})

	t.Run("not in aliases or model_name", func(t *testing.T) {
		cfgPath := writeDerivedJSON(t, map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "actual-model",
			"aliases":    []string{"qfn"},
			"args":       []string{},
		})
		c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--parallel", "1"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewStrataServer(c.Strata, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		defer ts.Close()

		// Каталожные имена не в aliases/model_name: генерация -> 404 model_not_found (S11 / R8), /props -> 404.
		catalogLike := []string{
			"qwen3.8-flash-next-iq3",
			"qwen3.6-35b",
			"hy4-flash-q4",
			"other-iq3_s",
			"model-ud-q4_k_xl",
			"model-sq-15",
		}
		for _, name := range catalogLike {
			r, err := http.Get(ts.URL + "/props?model=" + name)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if r.StatusCode != 404 {
				t.Fatalf("/props?model=%s status = %d, want 404", name, r.StatusCode)
			}
			pr, err := http.Post(ts.URL+"/v1/chat/completions", "application/json",
				strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, name)))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(pr.Body)
			pr.Body.Close()
			if pr.StatusCode != 404 || !strings.Contains(string(b), "model_not_found") {
				t.Fatalf("model=%q: status=%d body=%s", name, pr.StatusCode, b)
			}
		}

		// Чужое имя другого вида -> /props 404, генерация 200; пустое -> 200.
		r, err := http.Get(ts.URL + "/props?model=foreign-name")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 404 {
			t.Fatalf("/props?model=foreign-name status = %d, want 404", r.StatusCode)
		}
		for _, body := range []string{
			`{"model":"foreign-name","messages":[{"role":"user","content":"hi"}]}`,
			`{"messages":[{"role":"user","content":"hi"}]}`,
			`{"model":"","messages":[{"role":"user","content":"hi"}]}`,
		} {
			pr, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			pr.Body.Close()
			if pr.StatusCode != 200 {
				t.Fatalf("body %s -> status %d, want 200", body, pr.StatusCode)
			}
		}
		// Точное совпадение с model_name и alias -> /props 200.
		for _, okName := range []string{"actual-model", "qfn"} {
			r, err := http.Get(ts.URL + "/props?model=" + okName)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if r.StatusCode != 200 {
				t.Fatalf("/props?model=%s status = %d, want 200", okName, r.StatusCode)
			}
		}
	})
}

func TestStrataModeServiceRoutes(t *testing.T) {
	cfgPath := writeDerivedJSON(t, map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\tok`,
		"model_name": "qwen4",
		"aliases":    []string{"qwen4"},
		"args":       []string{},
	})
	c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--parallel", "1"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewStrataServer(c.Strata, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	checkLoaded := func(want bool) {
		t.Helper()
		r, err := http.Get(ts.URL + "/health")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var h struct {
			Loaded bool `json:"loaded"`
		}
		if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
			t.Fatal(err)
		}
		if h.Loaded != want {
			t.Fatalf("loaded = %v, want %v", h.Loaded, want)
		}
	}

	checkLoaded(true)
	for _, tc := range []struct {
		path string
		body string
		want bool
	}{
		{"/v1/unload", `{}`, false},
		{"/v1/load", `{}`, true},
		{"/v1/vram", `{"loaded":false}`, false},
		{"/v1/vram", `{"loaded":true}`, true},
		{"/v1/vram", ``, false},
	} {
		r, err := http.Post(ts.URL+tc.path, "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("POST %s status = %d", tc.path, r.StatusCode)
		}
		checkLoaded(tc.want)
	}
}

func TestStrataModeTotalSlots(t *testing.T) {
	for _, n := range []int{1, 3} {
		cfgPath := writeDerivedJSON(t, map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "qwen4",
			"args":       []string{"--max-context", "65536"},
		})
		c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--parallel", fmt.Sprintf("%d", n)}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewStrataServer(c.Strata, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		r, err := http.Get(ts.URL + "/props")
		if err != nil {
			ts.Close()
			t.Fatal(err)
		}
		var props struct {
			TotalSlots int `json:"total_slots"`
		}
		_ = json.NewDecoder(r.Body).Decode(&props)
		r.Body.Close()
		ts.Close()
		if props.TotalSlots != n {
			t.Fatalf("total_slots = %d, want %d", props.TotalSlots, n)
		}
	}

	// Конфликт при --batch или --slots в args.
	exe := testutil.BuildFakeUpstream(t)
	for _, badArg := range [][]string{{"--batch", "4"}, {"--slots=2"}} {
		cfgPath := writeDerivedJSON(t, map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "qwen4",
			"args":       badArg,
		})
		cmd := exec.Command(exe, "-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--host", "127.0.0.1", "--port", "18191", "--parallel", "1")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected exit error for %q, output: %s", badArg, out)
		}
		if !strings.Contains(string(out), "--parallel conflicts with an explicit --batch/--slots in the saved engine args") {
			t.Fatalf("unexpected conflict output for %q: %s", badArg, out)
		}
	}
}

func TestStrataModeRecord(t *testing.T) {
	root := filepath.Join(t.TempDir(), "strata")
	testutil.FakeStrata(t, root,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("strata-qwen4.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "qwen4-model",
			"args":       []string{"--max-context", "65536", "--prefill", "2048"},
		}),
		testutil.WithFakeStrataPreset([]string{"--prefill", "512", "--kv-resident", "1024"}),
	)
	canonRoot, err := config.Canonical(root)
	if err != nil {
		t.Fatal(err)
	}
	rcPath := filepath.Join(canonRoot, "install", "strata-qwen4.json")
	fixtureEnv := []string{
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"LOCALLM_TEST_MARKER=1",
	}
	port := testutil.FreePort(t)
	h := runtime.Host{
		Port:      port,
		RunDir:    filepath.Join(t.TempDir(), "run"),
		LogDir:    filepath.Join(t.TempDir(), "logs"),
		LogMaxMiB: 10,
		Environ:   fixtureEnv,
	}
	m := config.Model{
		ID:   "qwen4",
		Base: "qwen4",
		RT:   config.RuntimeSpec{ID: "strata-q4", Kind: kinds.KindStrata, Dir: canonRoot, Available: true},
		Path: rcPath,
		Args: []string{"--max-context", "262144"},
	}
	launch, err := runtime.Prepare(m, h)
	if err != nil {
		t.Fatal(err)
	}

	recPath := filepath.Join(t.TempDir(), "strata-record.jsonl")
	envWithRec := append(append([]string{}, launch.Env...), RecordEnv+"="+recPath)
	_, baseURL, job := startStrataProcess(t, launch.Exe, launch.Args, launch.Dir, envWithRec, port)
	if n := jobActiveProcesses(t, job); n != 2 {
		t.Fatalf("Q1: active processes in job = %d, want 2 (parent + child engine)", n)
	}

	// Запросы: /health, /props?model=qwen4&autoload=false, POST /v1/chat/completions.
	r1, err := http.Get(baseURL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	r1.Body.Close()

	r2, err := http.Get(baseURL + "/props?model=qwen4&autoload=false")
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 200 {
		t.Fatalf("/props status = %d", r2.StatusCode)
	}

	reqBody := `{"model":"qwen4","messages":[{"role":"user","content":"hello"}]}`
	r3, err := http.Post(baseURL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	r3.Body.Close()
	if r3.StatusCode != 200 {
		t.Fatalf("/v1/chat/completions status = %d", r3.StatusCode)
	}

	lines := strings.Split(strings.TrimSpace(readFile(t, recPath)), "\n")
	if len(lines) < 4 {
		t.Fatalf("expected start + at least 3 requests, got %d lines", len(lines))
	}
	var startRec struct {
		Type       string         `json:"type"`
		Exe        string         `json:"exe"`
		Args       []string       `json:"args"`
		Env        []string       `json:"env"`
		Config     map[string]any `json:"config"`
		EngineArgs []string       `json:"engine_args"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &startRec); err != nil {
		t.Fatal(err)
	}
	if startRec.Type != "start" || startRec.Exe == "" || !reflect.DeepEqual(startRec.Args, launch.Args) {
		t.Fatalf("start mismatch: type=%q exe=%q args=%q wantArgs=%q", startRec.Type, startRec.Exe, startRec.Args, launch.Args)
	}
	if !slices.Contains(startRec.Env, "LOCALLM_TEST_MARKER=1") || !slices.Contains(startRec.Env, "STRATA_NO_PRESET=1") {
		t.Fatalf("recorded env missing expected fixture/host markers (count=%d)", len(startRec.Env))
	}
	if startRec.Config["host"] != "127.0.0.1" {
		t.Fatalf("start config host = %v", startRec.Config["host"])
	}
	wantEngineArgs := []string{"--prefill", "2048", "--max-context", "262144"}
	if !reflect.DeepEqual(startRec.EngineArgs, wantEngineArgs) {
		t.Fatalf("engine_args with STRATA_NO_PRESET=1: %q, want %q", startRec.EngineArgs, wantEngineArgs)
	}

	// Проверяем записанные запросы со счётчиком.
	type reqRec struct {
		Type   string `json:"type"`
		Seq    int    `json:"seq"`
		Method string `json:"method"`
		Path   string `json:"path"`
		Query  string `json:"query"`
		Body   string `json:"body"`
	}
	var reqs []reqRec
	for _, l := range lines[1:] {
		var r reqRec
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r.Type == "request" {
			reqs = append(reqs, r)
		}
	}
	if len(reqs) < 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	lastThree := reqs[len(reqs)-3:]
	if lastThree[0].Method != "GET" || lastThree[0].Path != "/health" ||
		lastThree[1].Method != "GET" || lastThree[1].Path != "/props" || lastThree[1].Query != "model=qwen4&autoload=false" ||
		lastThree[2].Method != "POST" || lastThree[2].Path != "/v1/chat/completions" || lastThree[2].Body != reqBody {
		t.Fatalf("recorded requests = %+v", lastThree)
	}
	if !(lastThree[0].Seq < lastThree[1].Seq && lastThree[1].Seq < lastThree[2].Seq) {
		t.Fatalf("request seq not strictly increasing: %+v", lastThree)
	}
	// После завершения родителя в job оба процесса (сервер и дочерний движок) остаются живы до закрытия job;
	// проверим повторно, что дочерний движок не упал за время запросов.
	if n := jobActiveProcesses(t, job); n != 2 {
		t.Fatalf("Q1: active processes in job after requests = %d, want 2", n)
	}

	// Контроль без STRATA_NO_PRESET: пресет из preset.json накладывается на engine_args (J8).
	t.Run("preset applied without STRATA_NO_PRESET", func(t *testing.T) {
		port2 := testutil.FreePort(t)
		h2 := h
		h2.Port = port2
		l2, err := runtime.Prepare(m, h2)
		if err != nil {
			t.Fatal(err)
		}
		var envNoPreset []string
		for _, e := range l2.Env {
			if !strings.HasPrefix(strings.ToUpper(e), "STRATA_NO_PRESET=") {
				envNoPreset = append(envNoPreset, e)
			}
		}
		rec2 := filepath.Join(t.TempDir(), "record-preset.jsonl")
		envNoPreset = append(envNoPreset, RecordEnv+"="+rec2)
		_, _, job2 := startStrataProcess(t, l2.Exe, l2.Args, l2.Dir, envNoPreset, port2)
		if n := jobActiveProcesses(t, job2); n != 2 {
			t.Fatalf("Q1 preset: active processes in job = %d, want 2", n)
		}

		firstLine := strings.Split(strings.TrimSpace(readFile(t, rec2)), "\n")[0]
		var sr struct {
			EngineArgs []string `json:"engine_args"`
		}
		if err := json.Unmarshal([]byte(firstLine), &sr); err != nil {
			t.Fatal(err)
		}
		wantWithPreset := []string{"--max-context", "262144", "--prefill", "512", "--kv-resident", "1024"}
		if !reflect.DeepEqual(sr.EngineArgs, wantWithPreset) {
			t.Fatalf("engine_args without STRATA_NO_PRESET = %q, want %q", sr.EngineArgs, wantWithPreset)
		}
	})

	// Режим spawn-first (J6): первая инструкция main запускает потомка и создаёт маркер.
	t.Run("spawn-first mode", func(t *testing.T) {
		port3 := testutil.FreePort(t)
		marker := filepath.Join(t.TempDir(), "spawn-first.marker")
		env := append(slices.Clone(fixtureEnv), SpawnFirstEnv+"="+marker)
		_, _, job3 := startStrataProcess(t, testutil.BuildFakeUpstream(t), []string{"--port", fmt.Sprintf("%d", port3)}, "", env, port3)
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("spawn-first marker not created: %v", err)
		}
		if n := jobActiveProcesses(t, job3); n != 2 {
			t.Fatalf("Q1 spawn-first: active processes in job = %d, want 2 (parent + child)", n)
		}
	})
}

func TestStrataServerWaitContextCancels(t *testing.T) {
	// Дымовая проверка: Run в режиме strata запускает дочерний процесс, останавливается по ctx и не оставляет дочернего процесса.
	cfgPath := writeDerivedJSON(t, map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\tok`,
		"model_name": "qwen4",
		"args":       []string{"--max-context", "65536"},
	})
	port := testutil.FreePort(t)
	c, err := ParseFlags([]string{"-m", "serve.server", "--engine", "strata", "--config", cfgPath, "--host", "127.0.0.1", "--port", fmt.Sprintf("%d", port), "--parallel", "1"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// Свой дескриптор потомка — дубликат дескриптора его os.Process, пока тот не ожидан: проверки и уборка идут по
	// нему, без повторного открытия по PID.
	var childH atomic.Uintptr
	c.Strata.ChildExe = testutil.BuildFakeUpstream(t)
	c.Strata.OnChild = func(p *os.Process) {
		_ = p.WithHandle(func(h uintptr) {
			var dup windows.Handle
			cur := windows.CurrentProcess()
			if windows.DuplicateHandle(cur, windows.Handle(h), cur, &dup,
				windows.SYNCHRONIZE|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0) == nil {
				childH.Store(uintptr(dup))
			}
		})
	}
	t.Cleanup(func() {
		if h := windows.Handle(childH.Load()); h != 0 {
			windows.CloseHandle(h)
		}
	})
	alive := func(h windows.Handle) bool {
		ev, err := windows.WaitForSingleObject(h, 0)
		return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, c, io.Discard, io.Discard, func(int) {})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			r.Body.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	h := windows.Handle(childH.Load())
	if h == 0 || !alive(h) {
		cancel()
		<-done
		t.Fatalf("expected live child process during Run, got handle=%v", h)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if alive(h) {
		_ = windows.TerminateProcess(h, 1)
		t.Fatal("child process remained alive after Run returned")
	}
}
