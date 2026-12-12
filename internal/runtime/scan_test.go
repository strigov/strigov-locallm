//go:build windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func scanStrataOK(t *testing.T, s *RunScanner, roots ...string) ScanResult {
	t.Helper()
	res, err := s.Scan(context.Background(), roots)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return res
}

func scanPaths(res ScanResult) []string {
	out := make([]string, len(res.Files))
	for i, f := range res.Files {
		out[i] = f.Path
	}
	return out
}

// U8 §15.2: поиск run-конфигов — лимиты глубины (3) и числа (200), размер (1 МиБ), пропуск shared-settings, junction не обходится, испорченный JSON — запись с ошибкой, topology_unsupported.
func TestU8ScanRunConfigs(t *testing.T) {
	t.Run("filter metadata topology broken json shared-settings junction", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		writeRunConfigObj(t, filepath.Join(outside, "strata-outside.json"), baseRunConfig([]string{"--max-context", "8192"}, nil))

		// Допустимый run-конфиг с shape_title, контекстом и картинками.
		valid := filepath.Join(root, "install", "STRATA-Qfn.JSON")
		writeRunConfigObj(t, valid, map[string]any{
			"exe":         "component:strata-engine",
			"tokenizer":   `C:\Strata\tok`,
			"model_name":  "qwen3.8-flash-next",
			"shape_title": "IQ3_XXS",
			"args":        []string{"--max-context", "65536"},
			"vision":      map[string]any{"gpu": false},
		})
		// Run-конфиг с неподдерживаемой топологией.
		topo := filepath.Join(root, "install", "strata-multi.json")
		writeRunConfigObj(t, topo, baseRunConfig([]string{"--max-context", "32768"}, map[string]any{
			"model_name": "multi-gpu",
			"gpu":        []int{0, 1},
		}))
		// Файлы, которые должны быть пропущены.
		writeRunConfigObj(t, filepath.Join(root, "install", "strata-qfn.shared-settings.json"), baseRunConfig([]string{}, nil))
		writeRunConfigObj(t, filepath.Join(root, "install", "STRATA-QFN.SHARED-SETTINGS.JSON"), baseRunConfig([]string{}, nil))
		writeRunConfigObj(t, filepath.Join(root, "install", "other.json"), baseRunConfig([]string{}, nil))

		// Испорченный JSON.
		bad := filepath.Join(root, "strata-bad.json")
		if err := os.WriteFile(bad, []byte("{not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Файл больше 1 МиБ.
		big := filepath.Join(root, "strata-big.json")
		if err := os.WriteFile(big, make([]byte, kinds.MaxRunConfigSize+10), 0o600); err != nil {
			t.Fatal(err)
		}
		// Junction внутрь outside не обходится.
		makeJunction(t, filepath.Join(root, "terminal", "current"), outside)

		res := scanStrataOK(t, NewRunScanner(gguf.Limits{}, nil), root)
		if res.Truncated {
			t.Fatal("unexpected truncated")
		}
		if want := []string{valid, topo}; !slices.Equal(scanPaths(res), want) {
			t.Fatalf("files = %q, want %q (errors: %+v)", scanPaths(res), want, res.Errors)
		}
		f0 := res.Files[0]
		if f0.ModelName != "qwen3.8-flash-next" || f0.ShapeTitle != "IQ3_XXS" || f0.ContextLength != 65536 || !f0.Vision || f0.Warning != "" {
			t.Fatalf("valid file = %+v", f0)
		}
		f1 := res.Files[1]
		if f1.ModelName != "multi-gpu" || f1.ContextLength != 32768 || f1.Warning != kinds.WarnTopologyUnsupported {
			t.Fatalf("topo file = %+v", f1)
		}
		errMap := map[string]string{}
		for _, e := range res.Errors {
			errMap[e.Path] = e.Message
			if strings.Contains(strings.ToLower(e.Message), strings.ToLower(filepath.Base(root))) {
				t.Fatalf("error message leaks path: %q", e.Message)
			}
		}
		if len(errMap) != 2 || errMap[bad] == "" || errMap[big] == "" {
			t.Fatalf("errors = %q", errMap)
		}
	})

	t.Run("depth limit 3", func(t *testing.T) {
		root := t.TempDir()
		f3 := filepath.Join(root, "1", "2", "3", "strata-d3.json")
		writeRunConfigObj(t, f3, baseRunConfig([]string{}, nil))
		f4 := filepath.Join(root, "1", "2", "3", "4", "strata-d4.json")
		writeRunConfigObj(t, f4, baseRunConfig([]string{}, nil))
		fz := filepath.Join(root, "z", "strata-z.json")
		writeRunConfigObj(t, fz, baseRunConfig([]string{}, nil))

		res := scanStrataOK(t, NewRunScanner(gguf.Limits{}, nil), root)
		if !res.Truncated {
			t.Fatal("expected Truncated at depth > 3")
		}
		if want := []string{f3, fz}; !slices.Equal(scanPaths(res), want) {
			t.Fatalf("files = %q, want %q (errors: %+v)", scanPaths(res), want, res.Errors)
		}
	})

	t.Run("files limit 200", func(t *testing.T) {
		s := NewRunScanner(gguf.Limits{}, nil)
		if s.limits.Depth != 3 || s.limits.Files != 200 {
			t.Fatalf("default limits = %+v, want Depth 3 Files 200", s.limits)
		}
		root := t.TempDir()
		for i := range 201 {
			p := filepath.Join(root, fmt.Sprintf("strata-%03d.json", i))
			writeRunConfigObj(t, p, baseRunConfig([]string{}, nil))
		}
		res := scanStrataOK(t, s, root)
		if !res.Truncated || len(res.Files) != 200 {
			t.Fatalf("files = %d, truncated = %v (errors: %+v)", len(res.Files), res.Truncated, res.Errors)
		}
	})

	t.Run("Q7 gguf.DefaultLimits clamped to 3 and 200", func(t *testing.T) {
		s := NewRunScanner(gguf.DefaultLimits, nil)
		if s.limits.Depth != 3 || s.limits.Files != 200 {
			t.Fatalf("clamped limits = %+v, want Depth 3 Files 200", s.limits)
		}
		root := t.TempDir()
		f3 := filepath.Join(root, "1", "2", "3", "strata-d3.json")
		writeRunConfigObj(t, f3, baseRunConfig([]string{}, nil))
		f4 := filepath.Join(root, "1", "2", "3", "4", "strata-d4.json")
		writeRunConfigObj(t, f4, baseRunConfig([]string{}, nil))
		res := scanStrataOK(t, s, root)
		if !res.Truncated || !slices.Equal(scanPaths(res), []string{f3}) {
			t.Fatalf("files = %q, truncated = %v", scanPaths(res), res.Truncated)
		}
	})

	t.Run("Q6 scanKey preserves canonical case", func(t *testing.T) {
		if config.RootsKey([]string{`C:\CaseSensitive\A`}) == config.RootsKey([]string{`C:\CaseSensitive\a`}) {
			t.Fatal("RootsKey must not lowercase paths")
		}
	})

	t.Run("Q9 deadline expiry in worker skips without empty file and sets Truncated", func(t *testing.T) {
		root := t.TempDir()
		f1 := filepath.Join(root, "strata-1.json")
		f2 := filepath.Join(root, "strata-2.json")
		writeRunConfigObj(t, f1, baseRunConfig([]string{}, map[string]any{"model_name": "m1"}))
		writeRunConfigObj(t, f2, baseRunConfig([]string{}, map[string]any{"model_name": "m2"}))

		// Q12: синхронизированный переход за дедлайн — отправитель уже прошёл проверку срока и заблокирован на передаче
		// второго индекса (проверка ReadFiles напрямую + RunScanner с управляемыми часами).
		var now atomic.Int64
		now.Store(100)
		s := NewRunScanner(gguf.Limits{Depth: 3, Entries: 1000, Files: 200, Workers: 1, Timeout: 10 * time.Second},
			func() time.Time { return time.Unix(now.Load(), 0) })

		// Сначала проверяем напрямую на gguf.ReadFiles, что пропуск на стороне воркера после jobs <- 1 не вызывает fn(1).
		var expiredFlag atomic.Bool
		var sendCalls atomic.Int32
		workerAt0 := make(chan struct{})
		release0 := make(chan struct{})
		var called [2]atomic.Bool
		go func() {
			<-workerAt0
			// Ждём, пока отправитель вызовет expired() перед отправкой индекса 1 (call #3: #1 send 0, #2 worker 0, #3 send 1).
			waitFor(t, "sender check before index 1", func() bool { return sendCalls.Load() >= 3 })
			// Даём отправителю войти в jobs <- 1 (небуферизованный канал заблокирует его до возврата worker из fn(0)).
			time.Sleep(15 * time.Millisecond)
			expiredFlag.Store(true)
			close(release0)
		}()
		gguf.ReadFiles([]string{f1, f2}, 1, func() bool {
			sendCalls.Add(1)
			return expiredFlag.Load()
		}, func(i int, path string) {
			called[i].Store(true)
			if i == 0 {
				close(workerAt0)
				<-release0
			}
		})
		if !called[0].Load() || called[1].Load() {
			t.Fatalf("Q12 ReadFiles: called[0]=%v called[1]=%v, want true/false", called[0].Load(), called[1].Load())
		}

		// И проверяем сам RunScanner с управляемыми часами через readFile.
		now.Store(100)
		origRead := s.readFile
		s.readFile = func(path string) (ScanRunConfig, error) {
			res, err := origRead(path)
			now.Store(120)
			return res, err
		}
		res := scanStrataOK(t, s, root)
		if !res.Truncated {
			t.Fatal("expected Truncated=true when worker skips due to deadline")
		}
		if len(res.Files) != 1 || res.Files[0].Path != f1 {
			t.Fatalf("expected only first file without empty entries, got %+v", res.Files)
		}
	})

	t.Run("Q11 root replaced by junction is not traversed", func(t *testing.T) {
		outside := t.TempDir()
		writeRunConfigObj(t, filepath.Join(outside, "strata-secret.json"), baseRunConfig([]string{}, nil))
		savedRoot := filepath.Join(t.TempDir(), "models")
		makeJunction(t, savedRoot, outside)

		res := scanStrataOK(t, NewRunScanner(gguf.Limits{}, nil), savedRoot)
		if len(res.Files) != 0 {
			t.Fatalf("junction root must not yield files from target, got %+v", res.Files)
		}
		if len(res.Errors) == 0 {
			t.Fatal("expected error for junction root")
		}
	})
}

// G1 (AC32) §15.2: одновременные поиски run-конфигов объединяются только при том же упорядоченном наборе канонических корней.
func TestG1RunConfigScanSingleflight(t *testing.T) {
	r1, r2 := t.TempDir(), t.TempDir()
	f1 := filepath.Join(r1, "strata-one.json")
	f2 := filepath.Join(r2, "strata-two.json")
	writeRunConfigObj(t, f1, baseRunConfig([]string{}, map[string]any{"model_name": "m1"}))
	writeRunConfigObj(t, f2, baseRunConfig([]string{}, map[string]any{"model_name": "m2"}))

	s := NewRunScanner(gguf.Limits{Timeout: time.Hour}, nil)
	gate := make(chan struct{})
	var reads atomic.Int32
	origRead := s.readFile
	s.readFile = func(path string) (ScanRunConfig, error) {
		if path == f1 && reads.Add(1) == 1 {
			<-gate
		}
		return origRead(path)
	}

	type out struct {
		res ScanResult
		err error
	}
	c1, c2, c3, c4 := make(chan out, 1), make(chan out, 1), make(chan out, 1), make(chan out, 1)

	go func() { r, err := s.Scan(context.Background(), []string{r1}); c1 <- out{r, err} }()
	waitFor(t, "first read to block", func() bool { return reads.Load() == 1 })

	go func() { r, err := s.Scan(context.Background(), []string{r2}); c2 <- out{r, err} }()
	go func() { r, err := s.Scan(context.Background(), []string{r1, r2}); c3 <- out{r, err} }()
	go func() {
		r, err := s.Scan(context.Background(), []string{r1 + string(filepath.Separator) + "."})
		c4 <- out{r, err}
	}()

	waitFor(t, "3 started and 1 joined", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.started == 3 && s.joined == 1
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Scan(ctx, []string{r1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait = %v", err)
	}

	close(gate)
	o1, o2, o3, o4 := <-c1, <-c2, <-c3, <-c4
	for i, o := range []out{o1, o2, o3, o4} {
		if o.err != nil {
			t.Fatalf("call %d failed: %v", i+1, o.err)
		}
	}
	if !slices.Equal(scanPaths(o1.res), []string{f1}) || !slices.Equal(scanPaths(o4.res), []string{f1}) {
		t.Fatalf("R1 results = %q / %q", scanPaths(o1.res), scanPaths(o4.res))
	}
	if !slices.Equal(scanPaths(o2.res), []string{f2}) {
		t.Fatalf("R2 result = %q", scanPaths(o2.res))
	}
	if !slices.Equal(scanPaths(o3.res), []string{f1, f2}) {
		t.Fatalf("R1+R2 result = %q", scanPaths(o3.res))
	}
	s.mu.Lock()
	started, joined := s.started, s.joined
	s.mu.Unlock()
	if started != 3 || joined != 1 { // вызов с завершённым ctx возвращает ошибку сразу и не присоединяется (Q15)
		t.Fatalf("started=%d joined=%d", started, joined)
	}

	// Q11: пока идёт поиск по обычному каталогу target, параллельный поиск по junction на этот каталог не присоединяется и даёт ошибку.
	t.Run("junction root does not join in-flight scan of target", func(t *testing.T) {
		target := t.TempDir()
		tf := filepath.Join(target, "strata-target.json")
		writeRunConfigObj(t, tf, baseRunConfig([]string{}, map[string]any{"model_name": "t"}))
		jRoot := filepath.Join(t.TempDir(), "jroot")
		makeJunction(t, jRoot, target)

		sc := NewRunScanner(gguf.Limits{Timeout: time.Hour}, nil)
		gate2 := make(chan struct{})
		var reads2 atomic.Int32
		orig2 := sc.readFile
		sc.readFile = func(path string) (ScanRunConfig, error) {
			if path == tf && reads2.Add(1) == 1 {
				<-gate2
			}
			return orig2(path)
		}

		chTarget := make(chan out, 1)
		go func() { r, err := sc.Scan(context.Background(), []string{target}); chTarget <- out{r, err} }()
		waitFor(t, "target scan blocked", func() bool { return reads2.Load() == 1 })

		jCtx, jCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer jCancel()
		jRes, jErr := sc.Scan(jCtx, []string{jRoot})
		if jErr != nil {
			close(gate2)
			<-chTarget
			t.Fatal(jErr)
		}
		if len(jRes.Files) != 0 || len(jRes.Errors) == 0 {
			close(gate2)
			<-chTarget
			t.Fatalf("junction root scan joined or returned files: files=%+v errors=%+v", jRes.Files, jRes.Errors)
		}
		sc.mu.Lock()
		st, jn := sc.started, sc.joined
		sc.mu.Unlock()
		if st != 1 || jn != 0 {
			close(gate2)
			<-chTarget
			t.Fatalf("expected started=1 joined=0, got started=%d joined=%d", st, jn)
		}
		close(gate2)
		tOut := <-chTarget
		if tOut.err != nil || !slices.Equal(scanPaths(tOut.res), []string{tf}) {
			t.Fatalf("target scan = %+v, err=%v", tOut.res, tOut.err)
		}
	})
}

// Q15: подготовка корней (os.Lstat и ключ корней) зависла на пропавшем сетевом корне — Scan возвращает ошибку ctx
// в срок, а не ждёт её.
func TestRunScanRootPrepBounded(t *testing.T) {
	for _, stage := range []string{"lstat", "key"} {
		t.Run(stage, func(t *testing.T) {
			release := make(chan struct{})
			oldLstat, oldKey := lstatRoot, runRootsKey
			if stage == "lstat" {
				lstatRoot = func(p string) (os.FileInfo, error) {
					<-release // Lstat без ctx завис в системном вызове
					return nil, errors.New("released")
				}
			} else {
				runRootsKey = func([]string) string {
					<-release // Canonical без ctx завис в системном вызове
					return "released"
				}
			}
			t.Cleanup(func() {
				close(release)
				lstatRoot, runRootsKey = oldLstat, oldKey
			})
			s := NewRunScanner(DefaultScanLimits, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			start := time.Now()
			if _, err := s.Scan(ctx, []string{t.TempDir()}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err %v", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("waited %v", d)
			}
		})
	}
}
