//go:build windows

package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/fakeupstream"
	"github.com/strigov/strigov-locallm/internal/runtime"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// strataRig — супервизор над поддельной установкой Strata (fakeupstream.exe под именем python.exe) во временной папке.
type strataRig struct {
	s    *Supervisor
	log  *lockedBuffer
	root string // папка рантайма
	tmp  string
	rec  string // файл записи поддельного сервера (LOCALLM_FAKE_RECORD)
	rt   config.RuntimeSpec
	host runtime.Host
}

func newStrataRig(t *testing.T, opts ...testutil.StrataOption) *strataRig {
	t.Helper()
	tmp := t.TempDir()
	root := testutil.FakeStrata(t, filepath.Join(tmp, "Strata"), append([]testutil.StrataOption{testutil.WithFakeStrataExe()}, opts...)...)
	canon, err := config.Canonical(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Path: filepath.Join(tmp, "locallm.yaml"),
		Llama:   config.Llama{Port: testutil.FreePort(t), LoadTimeout: 30 * time.Second, StopTimeout: 2 * time.Second, LogLines: 1000},
		Logging: config.Logging{Dir: filepath.Join(tmp, "logs"), MaxSizeMiB: 10}}
	r := &strataRig{log: &lockedBuffer{}, root: canon, tmp: tmp, rec: filepath.Join(tmp, "record.jsonl"),
		rt: config.RuntimeSpec{ID: "st", Kind: kinds.KindStrata, Dir: canon, Available: true}}
	t.Setenv(fakeupstream.RecordEnv, r.rec)
	r.s = New(cfg, slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r.s.pollInterval = 50 * time.Millisecond
	r.s.portWait = 500 * time.Millisecond
	r.host = runtime.HostFrom(cfg)
	t.Cleanup(func() { releaseTree(r.s) }) // сервер и движок — в job запуска; завершение по дескриптору job, не по PID
	return r
}

// model — модель Strata s с run-конфигом из args и extra (ключи верхнего уровня) и переопределениями modelArgs.
func (r *strataRig) model(t *testing.T, args []string, extra map[string]any, modelArgs ...string) config.Model {
	t.Helper()
	rc := map[string]any{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "m", "args": args}
	for k, v := range extra {
		rc[k] = v
	}
	data, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.root, "install", "strata-s.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return config.Model{ID: "s", Base: "s", RT: r.rt, Path: path, Args: modelArgs}
}

type strataStart struct {
	Type       string   `json:"type"`
	PID        int      `json:"pid"`
	EnginePID  int      `json:"engine_pid"`
	Args       []string `json:"args"`
	Env        []string `json:"env"`
	EngineArgs []string `json:"engine_args"`
}

// starts — записи запуска поддельного сервера Strata; файла нет — nil.
func (r *strataRig) starts(t *testing.T) []strataStart {
	t.Helper()
	return readStarts(t, r.rec)
}

func readStarts(t *testing.T, path string) []strataStart {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []strataStart
	for _, l := range completeLines(data) {
		var s strataStart
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatal(err)
		}
		if s.Type == "start" {
			out = append(out, s)
		}
	}
	return out
}

// completeLines — строки файла, который дописывает другой процесс: только завершённые "\n"; недописанный хвост
// (и пустой только что созданный файл) пропускается.
func completeLines(data []byte) []string {
	s := string(data)
	end := strings.LastIndexByte(s, '\n')
	if end < 0 {
		return nil
	}
	var out []string
	for _, l := range strings.Split(s[:end], "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func envValue(env []string, name string) (string, bool) {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// dupJob — копия дескриптора job текущего запуска: по ней тест читает job после того, как супервизор закрыл свой.
func dupJob(t *testing.T, s *Supervisor) windows.Handle {
	t.Helper()
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	if p == nil || p.job == 0 {
		t.Fatal("no job for the current launch")
	}
	var h windows.Handle
	cur := windows.CurrentProcess()
	if err := windows.DuplicateHandle(cur, p.job, cur, &h, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return h
}

// jobPIDs — список процессов job (JobObjectBasicProcessIdList).
func jobPIDs(t *testing.T, job windows.Handle) []int {
	t.Helper()
	var list struct {
		Assigned, InList uint32
		IDs              [64]uintptr
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		t.Fatal(err)
	}
	var out []int
	for i := uint32(0); i < list.InList; i++ {
		out = append(out, int(list.IDs[i]))
	}
	return out
}

func wantLoadError(t *testing.T, err error, reason string) *LoadError {
	t.Helper()
	var le *LoadError
	if !errors.As(err, &le) || le.Reason != reason || le.ExitCode != -1 && reason != "exited" {
		t.Fatalf("want LoadError{%s}, got %#v", reason, err)
	}
	return le
}

// J1: готовность Strata — 200 без JSON — ожидание и одно предупреждение; loaded: false — ожидание; loaded: true — готово.
func TestJ1StrataReadiness(t *testing.T) {
	r := newStrataRig(t)
	m := r.model(t, []string{"--max-context", "8192"}, map[string]any{"fake": map[string]any{"loading": "1500ms", "health_non_json": 2}})
	start := time.Now()
	up, err := r.s.Start(context.Background(), m)
	if err != nil {
		t.Fatalf("Start: %v\n%s", err, r.log.String())
	}
	if el := time.Since(start); el < 1500*time.Millisecond {
		t.Fatalf("ready after %s, before loaded: true", el)
	}
	if up.Kind != "strata" || up.Model != "s" {
		t.Fatalf("upstream kind %q model %q", up.Kind, up.Model)
	}
	starts := r.starts(t)
	if len(starts) != 1 || starts[0].PID != up.PID || !testutil.ProcessAlive(starts[0].EnginePID) {
		t.Fatalf("starts %+v, upstream pid %d", starts, up.PID)
	}
	log := r.log.String()
	if n := strings.Count(log, "unexpected /health answer"); n != 1 {
		t.Fatalf("warnings about /health: %d\n%s", n, log)
	}
	for _, want := range []string{
		`msg="launch prepared" model=s runtime=st kind=strata source=`,
		`msg="llama-server started" model=s runtime=st kind=strata pid=` + strconv.Itoa(up.PID),
		`msg="llama-server ready" model=s runtime=st kind=strata pid=` + strconv.Itoa(up.PID),
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("log has no %q:\n%s", want, log)
		}
	}
	derived := filepath.Join(r.host.RunDir, runtime.RunKey("s"), "config.json")
	if !strings.Contains(log, "derived="+derived) {
		t.Fatalf("launch prepared without derived=%s:\n%s", derived, log)
	}
	if st := r.s.Status(); !st.Running || st.Model != "s" || st.PID != up.PID {
		t.Fatalf("status %+v", st)
	}
}

// J2 (AC20, AC34, AC41): ошибка Prepare — LoadError с причиной prepare или runtime_unavailable, процесса нет.
func TestJ2PrepareErrorNoProcess(t *testing.T) {
	refuse := func(t *testing.T, r *strataRig, m config.Model, reason, key string) *LoadError {
		t.Helper()
		_, err := r.s.Start(context.Background(), m)
		le := wantLoadError(t, err, reason)
		if key != "" && !strings.Contains(le.Error(), key) {
			t.Fatalf("message %q has no %q", le.Error(), key)
		}
		if len(le.Tail) != 1 || le.Tail[0] != le.Error() || le.Msg != le.Error() {
			t.Fatalf("tail %q msg %q", le.Tail, le.Msg)
		}
		if _, err := os.Stat(r.rec); !os.IsNotExist(err) {
			t.Fatalf("the fake Strata server ran: %v", err)
		}
		if r.s.Status().Running || r.s.gen != 0 {
			t.Fatal("a process was created")
		}
		quote := func(v string) string {
			if v == "" {
				return `""`
			}
			return v
		}
		want := `msg="launch refused" model=s runtime=` + quote(m.RT.ID) + ` reason=` + reason + ` key=` + quote(key)
		if !strings.Contains(r.log.String(), want) {
			t.Fatalf("log has no %q:\n%s", want, r.log.String())
		}
		return le
	}
	t.Run("AC20 several GPUs", func(t *testing.T) {
		r := newStrataRig(t)
		refuse(t, r, r.model(t, []string{"--max-context", "8192"}, map[string]any{"gpu": []int{0, 1}}), "prepare", "gpu")
	})
	t.Run("AC34", func(t *testing.T) {
		for _, tc := range []struct {
			name, key string
			args      []string
			extra     map[string]any
		}{
			{"peer-device", "--peer-device", []string{"--peer-device", "1"}, nil},
			{"expert-cache-device1 in user_args", "--expert-cache-device1", []string{"--max-context", "8192"},
				map[string]any{"user_args": []string{"--expert-cache-device1=auto"}}},
			{"layer-split", "--layer-split", []string{"--layer-split", "24"}, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newStrataRig(t)
				refuse(t, r, r.model(t, tc.args, tc.extra), "prepare", tc.key)
			})
		}
	})
	t.Run("AC41", func(t *testing.T) {
		hip := func(card int) map[string]any {
			return map[string]any{"backend": "hip", "gpu": 0, "hip_ordinal": 1, "vision": map[string]any{"gpu": true, "cuda_device": card}}
		}
		r := newStrataRig(t)
		refuse(t, r, r.model(t, []string{"--max-context", "8192"}, hip(0)), "prepare", "vision.cuda_device")
		up, err := r.s.Start(context.Background(), r.model(t, []string{"--max-context", "8192"}, hip(1)))
		if err != nil {
			t.Fatalf("cuda_device: 1: %v", err)
		}
		if starts := r.starts(t); len(starts) != 1 || starts[0].PID != up.PID {
			t.Fatalf("starts %+v", starts)
		}
	})
	t.Run("runtime folder is gone", func(t *testing.T) {
		r := newStrataRig(t)
		m := r.model(t, []string{"--max-context", "8192"}, nil)
		m.RT.Dir = filepath.Join(r.tmp, "gone")
		le := refuse(t, r, m, "runtime_unavailable", "")
		if want := `runtime "st" is not available: folder does not exist`; le.Error() != want {
			t.Fatalf("message %q, want %q", le.Error(), want)
		}
	})
	t.Run("zero RT", func(t *testing.T) {
		r := newStrataRig(t)
		m := r.model(t, []string{"--max-context", "8192"}, nil)
		m.RT = config.RuntimeSpec{}
		if le := refuse(t, r, m, "prepare", ""); le.Error() != "model runtime is not specified" {
			t.Fatalf("message %q", le.Error())
		}
	})
}

// J3: остановка дерева — после Stop нет ни сервера, ни «движка»; job пуст.
func TestJ3TreeStop(t *testing.T) {
	r := newStrataRig(t)
	up, err := r.s.Start(context.Background(), r.model(t, []string{"--max-context", "8192"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	st := r.starts(t)
	if len(st) != 1 || st[0].PID != up.PID || st[0].EnginePID == 0 || !testutil.ProcessAlive(st[0].EnginePID) {
		t.Fatalf("starts %+v", st)
	}
	job := dupJob(t, r.s)
	if pids := jobPIDs(t, job); !slices.Contains(pids, up.PID) || !slices.Contains(pids, st[0].EnginePID) {
		t.Fatalf("job processes %v, want server %d and engine %d", pids, up.PID, st[0].EnginePID)
	}
	if err := r.s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if testutil.ProcessAlive(up.PID) || testutil.ProcessAlive(st[0].EnginePID) {
		t.Fatal("a process of the tree survived Stop")
	}
	if n := activeProcesses(t, job); n != 0 {
		t.Fatalf("ActiveProcesses %d after Stop", n)
	}
	if r.s.Status().Running {
		t.Fatal("running after Stop")
	}
	if !strings.Contains(r.log.String(), `msg="backend tree stopped" model=s gen=1 waited_ms=`) {
		t.Fatalf("log:\n%s", r.log.String())
	}
	if info, ok := <-up.Done; !ok || info.Code == 0 {
		t.Fatalf("exit info %+v %v", info, ok)
	}
}

func activeProcesses(t *testing.T, job windows.Handle) uint32 {
	t.Helper()
	n, err := jobActiveProcesses(job)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// J4: сервер вышел сам, «движок» остался — дерево дочищено, событие выхода доставлено.
func TestJ4SelfExitCleanup(t *testing.T) {
	r := newStrataRig(t)
	up, err := r.s.Start(context.Background(), r.model(t, []string{"--max-context", "8192"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	r.s.mu.Lock()
	p := r.s.cur
	r.s.mu.Unlock()
	st := r.starts(t)
	if len(st) != 1 || !testutil.ProcessAlive(st[0].EnginePID) {
		t.Fatalf("starts %+v", st)
	}
	// Сервер выходит сам по сигналу теста — после захвата p и проверки живого движка (не по таймеру фикстуры).
	exitServer(t, r.s)
	select {
	case info := <-up.Done:
		if info.Code != 3 {
			t.Fatalf("exit info %+v", info)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no exit event")
	}
	// Дочистка завершена (закрыт p.cleaned) — строка «backend tree stopped» уже записана: treeStopped снимает s.cur
	// раньше, чем пишет её, поэтому одного !Running мало.
	select {
	case <-p.cleaned:
	case <-time.After(5 * time.Second):
		t.Fatal("tree cleanup did not finish")
	}
	if p.cleanErr != nil || r.s.Status().Running {
		t.Fatalf("cleanup %v, status %+v", p.cleanErr, r.s.Status())
	}
	if testutil.ProcessAlive(st[0].EnginePID) || testutil.ProcessAlive(up.PID) {
		t.Fatal("the engine survived the server")
	}
	if !strings.Contains(r.log.String(), `msg="backend tree stopped" model=s gen=1`) ||
		!strings.Contains(r.log.String(), `msg="llama-server exited" model=s runtime=st kind=strata pid=`+strconv.Itoa(up.PID)) {
		t.Fatalf("log:\n%s", r.log.String())
	}
	if _, err := r.s.Start(context.Background(), r.model(t, []string{"--max-context", "8192"}, nil)); err != nil {
		t.Fatalf("next Start: %v", err)
	}
}

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// J5: CREATE_BREAKAWAY_FROM_JOB не ставится; процесс запуска — в job запуска.
func TestJ5NoBreakaway(t *testing.T) {
	if spawnFlags != windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW || spawnFlags&windows.CREATE_BREAKAWAY_FROM_JOB != 0 {
		t.Fatalf("creation flags %#x", spawnFlags)
	}
	s, m := newTestSupervisor(t)
	up, err := s.Start(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	job := dupJob(t, s)
	// Дескриптор процесса запуска — его os.Process, не повторное открытие по PID.
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	var in int32
	var r uintptr
	var callErr error
	if err := p.cmd.Process.WithHandle(func(h uintptr) {
		r, _, callErr = isProcessInJob.Call(h, uintptr(job), uintptr(unsafe.Pointer(&in)))
	}); err != nil {
		t.Fatal(err)
	}
	if r == 0 || in == 0 || p.pid != up.PID {
		t.Fatalf("process %d is not in the launch job: %v", up.PID, callErr)
	}
	if up.Kind != "llama" {
		t.Fatalf("upstream kind %q", up.Kind)
	}
}

// J6 (AC17): потомок, созданный первой инструкцией процесса, — в job запуска; после Stop нет ни родителя, ни потомка.
func TestJ6SpawnFirstInJob(t *testing.T) {
	t.Run("child of the first instruction", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "marker.txt")
		t.Setenv(fakeupstream.SpawnFirstEnv, marker)
		s, m := newTestSupervisor(t)
		s.resumeDelay = 500 * time.Millisecond
		up, err := s.Start(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		job := dupJob(t, s)
		// PID потомка первой инструкции — из маркера fakeupstream (в job есть ещё conhost.exe).
		var child int
		schedtest.Eventually(t, 5*time.Second, func() bool {
			data, err := os.ReadFile(marker)
			child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			return err == nil && child > 0
		})
		h := holdProcess(t, child)
		if pids := jobPIDs(t, job); !slices.Contains(pids, child) || !slices.Contains(pids, up.PID) {
			t.Fatalf("job processes %v, want parent %d and child %d", pids, up.PID, child)
		}
		if !inJob(t, job, h) || handleExited(h, 0) {
			t.Fatalf("child %d is not running in the launch job", child)
		}
		if err := s.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if testutil.ProcessAlive(up.PID) || !handleExited(h, 0) {
			t.Fatalf("parent %d or child %d survived Stop", up.PID, child)
		}
	})
	t.Run("AssignProcessToJobObject fails", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "marker.txt")
		t.Setenv(fakeupstream.SpawnFirstEnv, marker)
		s, m := newTestSupervisor(t)
		var pid atomic.Int64
		s.assign = func(job, proc windows.Handle) error {
			id, _ := windows.GetProcessId(proc)
			pid.Store(int64(id))
			return errors.New("assign failed")
		}
		_, err := s.Start(context.Background(), m)
		le := wantLoadError(t, err, "spawn")
		if !strings.Contains(strings.Join(le.Tail, "\n"), "assign failed") {
			t.Fatalf("tail %q", le.Tail)
		}
		if pid.Load() == 0 || testutil.ProcessAlive(int(pid.Load())) {
			t.Fatalf("suspended process %d was not terminated", pid.Load())
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("the process executed its first instruction: %v", err)
		}
		if s.Status().Running {
			t.Fatal("running after spawn failure")
		}
	})
}

// J7 (AC18): отказ подтверждения — опрос job всегда сообщает один активный процесс.
func TestJ7TreeUnconfirmed(t *testing.T) {
	always := func(windows.Handle) (uint32, error) { return 1, nil }
	t.Run("а", func(t *testing.T) {
		s, m := newTestSupervisor(t)
		s.stopTimeout = 100 * time.Millisecond
		up, err := s.Start(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		// Шов только считает попытки (как в TestStopUnconfirmedAfterThreeAttempts): процесс жив, горутина wait не
		// запускает свою дочистку с тем же счётчиком. После проверок дерево завершает releaseTree по дескриптору job.
		s.terminate = func(*proc) error { calls.Add(1); return nil }
		s.jobActive = always
		start := time.Now()
		if err := s.Stop(context.Background()); !errors.Is(err, scheduler.ErrStopUnconfirmed) {
			t.Fatalf("Stop: %v", err)
		}
		if calls.Load() != 3 || time.Since(start) < 300*time.Millisecond {
			t.Fatalf("attempts %d in %s", calls.Load(), time.Since(start))
		}
		if st := s.Status(); !st.Running || st.PID != up.PID || st.Model != "a" {
			t.Fatalf("status %+v", st)
		}
		// Счётчик не должен меняться после Stop: попытки считает только сам Stop.
		time.Sleep(300 * time.Millisecond)
		if n := calls.Load(); n != 3 {
			t.Fatalf("attempts %d after Stop returned", n)
		}
	})
	t.Run("б", func(t *testing.T) {
		dir, rec := fakeLlamaDir(t)
		s, m := newTestSupervisor(t)
		var log lockedBuffer
		s.log = slog.New(slog.NewTextHandler(&log, nil))
		s.stopTimeout = 100 * time.Millisecond
		m.RT = config.LlamaRuntimeSpec(filepath.Join(dir, "llama-server.exe"), nil)
		s.jobActive = always
		up, err := s.Start(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		exitServer(t, s)
		select {
		case <-up.Done:
		case <-time.After(10 * time.Second):
			t.Fatal("no exit event")
		}
		schedtest.Eventually(t, 5*time.Second, func() bool {
			return strings.Contains(log.String(), `msg="backend tree did not exit" model=a gen=1 active=1`)
		})
		if st := s.Status(); !st.Running || st.PID != up.PID || st.Model != "a" {
			t.Fatalf("status %+v", st)
		}
		if _, err := s.Start(context.Background(), m); !errors.Is(err, scheduler.ErrStopUnconfirmed) {
			t.Fatalf("next Start: %v", err)
		}
		if n := len(launches(t, rec)); n != 1 {
			t.Fatalf("launches %d, want 1", n)
		}
	})
	t.Run("в", func(t *testing.T) {
		dir, rec := fakeLlamaDir(t)
		s, m := newTestSupervisor(t)
		s.stopTimeout = 100 * time.Millisecond
		m.RT = config.LlamaRuntimeSpec(filepath.Join(dir, "llama-server.exe"), nil)
		var calls atomic.Int32
		s.terminate = func(p *proc) error { calls.Add(1); return terminateJob(p) }
		s.jobActive = func(h windows.Handle) (uint32, error) {
			if calls.Load() <= 2 {
				return 1, nil
			}
			return jobActiveProcesses(h)
		}
		up, err := s.Start(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		exitServer(t, s)
		<-up.Done
		up2, err := s.Start(context.Background(), m)
		if err != nil {
			t.Fatalf("Start after the job was released: %v", err)
		}
		if calls.Load() != 3 || up2.PID == up.PID || len(launches(t, rec)) != 2 {
			t.Fatalf("attempts %d, pids %d %d, launches %d", calls.Load(), up.PID, up2.PID, len(launches(t, rec)))
		}
	})
}

// J8 (AC33): окружение и итоговые аргументы движка — STRATA_NO_PRESET=1, STRATA_* хоста нет, --prefill модели.
func TestJ8EnvAndPreset(t *testing.T) {
	t.Setenv("STRATA_COMPONENTS_DIR", `C:\evil`)
	r := newStrataRig(t, testutil.WithFakeStrataPreset([]string{"--prefill", "512", "--kv-resident", "1024"}))
	m := r.model(t, []string{"--max-context", "8192", "--prefill", "1024"}, nil, "--prefill", "2048")
	if _, err := r.s.Start(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	st := r.starts(t)
	if len(st) != 1 {
		t.Fatalf("starts %+v", st)
	}
	if v, ok := envValue(st[0].Env, "STRATA_NO_PRESET"); !ok || v != "1" {
		t.Fatalf("STRATA_NO_PRESET %q %v", v, ok)
	}
	if v, _ := envValue(st[0].Env, "STRATA_COMPONENTS_DIR"); v != filepath.Join(r.root, "components") {
		t.Fatalf("STRATA_COMPONENTS_DIR %q", v)
	}
	if want := []string{"--max-context", "8192", "--prefill", "2048"}; !reflect.DeepEqual(st[0].EngineArgs, want) {
		t.Fatalf("engine args %q, want %q", st[0].EngineArgs, want)
	}
	if err := r.s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Контроль шва: тот же запуск без STRATA_NO_PRESET накладывает пресет.
	rec2 := filepath.Join(r.tmp, "control.jsonl")
	var env []string
	for _, e := range st[0].Env {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "STRATA_NO_PRESET") && !strings.EqualFold(k, fakeupstream.RecordEnv) {
			env = append(env, e)
		}
	}
	args := slices.Clone(st[0].Args)
	for i := range args {
		if args[i] == "--port" {
			args[i+1] = strconv.Itoa(testutil.FreePort(t))
		}
	}
	cmd := exec.Command(filepath.Join(r.root, "terminal", "current", "python", "python.exe"), args...)
	cmd.Env = append(env, fakeupstream.RecordEnv+"="+rec2)
	startInTestJob(t, cmd) // сервер и его движок завершаются дескриптором job, не по PID
	schedtest.Eventually(t, 10*time.Second, func() bool { return len(readStarts(t, rec2)) == 1 })
	if want := []string{"--max-context", "8192", "--prefill", "512", "--kv-resident", "1024"}; !reflect.DeepEqual(readStarts(t, rec2)[0].EngineArgs, want) {
		t.Fatalf("control engine args %q, want %q", readStarts(t, rec2)[0].EngineArgs, want)
	}
}

// §7.2 v3: после самостоятельного выхода процесса опрос job идёт раз в 50 мс, а не холостым циклом
// (закрытый канал exited не должен будить ожидание опроса).
func TestTreePollAfterExitIsPaced(t *testing.T) {
	s, m := newTestSupervisor(t)
	s.stopTimeout = 300 * time.Millisecond
	var polls atomic.Int64
	s.jobActive = func(windows.Handle) (uint32, error) { polls.Add(1); return 1, nil }
	if _, err := s.Start(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	exitServer(t, s)
	select {
	case <-p.cleaned:
	case <-time.After(10 * time.Second):
		t.Fatal("tree cleanup did not finish")
	}
	if !errors.Is(p.cleanErr, scheduler.ErrStopUnconfirmed) {
		t.Fatalf("cleanErr %v", p.cleanErr)
	}
	// На попытку — опрос сразу и каждые 50 мс до stop_timeout включительно (300/50+1), плюс один при выходе процесса.
	if n, limit := polls.Load(), int64(3*(300/50+1)+1); n > limit {
		t.Fatalf("job polled %d times after exit, want at most %d", n, limit)
	}
}

// exitServer — самостоятельный выход сервера текущего запуска по сигналу теста (после успешного Start, без таймера
// фикстуры): TerminateProcess с кодом 3 по дескриптору его os.Process (WithHandle), без повторного открытия по PID.
func exitServer(t *testing.T, s *Supervisor) {
	t.Helper()
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	if p == nil {
		t.Fatal("no current launch")
	}
	var termErr error
	if err := p.cmd.Process.WithHandle(func(h uintptr) { termErr = windows.TerminateProcess(windows.Handle(h), 3) }); err != nil {
		t.Fatal(err)
	}
	if termErr != nil {
		t.Fatal(termErr)
	}
}

// holdProcess открывает дескриптор живого процесса (PID не переиспользуется, пока дескриптор открыт); закрывается в
// конце теста.
func holdProcess(t *testing.T, pid int) windows.Handle {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return h
}

// handleExited — процесс по дескриптору завершился за wait.
func handleExited(h windows.Handle, wait time.Duration) bool {
	ev, _ := windows.WaitForSingleObject(h, uint32(wait.Milliseconds()))
	return ev == windows.WAIT_OBJECT_0
}

// inJob — процесс по дескриптору h входит в job.
func inJob(t *testing.T, job, h windows.Handle) bool {
	t.Helper()
	var in int32
	if r, _, err := isProcessInJob.Call(uintptr(h), uintptr(job), uintptr(unsafe.Pointer(&in))); r == 0 {
		t.Fatal(err)
	}
	return in != 0
}

// startInTestJob запускает cmd приостановленным, помещает его в отдельный job теста и возобновляет; в конце теста
// job завершается дескриптором (вместе с потомками), без завершения по PID.
func startInTestJob(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: spawnFlags}
	job, err := newLaunchJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateJobObject(job, 1)
		_ = cmd.Wait()
		windows.CloseHandle(job)
	})
	var assignErr error
	if err := cmd.Process.WithHandle(func(h uintptr) { assignErr = assignToJob(job, windows.Handle(h)) }); err != nil || assignErr != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err, assignErr)
	}
	if err := resumeOnlyThread(uint32(cmd.Process.Pid)); err != nil {
		t.Fatal(err)
	}
}
