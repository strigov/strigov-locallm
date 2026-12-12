//go:build windows

package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

func writeRunConfigObj(t *testing.T, path string, obj map[string]any) {
	t.Helper()
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func baseRunConfig(args []string, extra map[string]any) map[string]any {
	m := map[string]any{
		"exe":        "component:strata-engine",
		"tokenizer":  `C:\Strata\packs\t\tokenizer`,
		"model_name": "test-model",
		"args":       args,
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v\n%s", link, target, err, out)
	}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

func assertNoFilesInDir(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("expected %s to have no entries, got %d", dir, len(ents))
	}
}

func assertPrepareError(t *testing.T, err error, wantReason, wantKey string) *Error {
	t.Helper()
	var re *Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *runtime.Error, got %T: %v", err, err)
	}
	if re.Reason != wantReason {
		t.Fatalf("reason = %q, want %q (msg: %s)", re.Reason, wantReason, re.Message)
	}
	if wantKey != "" {
		if re.Key != wantKey {
			t.Fatalf("key = %q, want %q (msg: %s)", re.Key, wantKey, re.Message)
		}
		if !strings.Contains(re.Message, wantKey) {
			t.Fatalf("message %q does not mention key %q", re.Message, wantKey)
		}
	}
	return re
}

// U2 §15.2: Prepare для llama — командная строка MVP с default_args рантайма, рабочий каталог, окружение, доступность.
func TestU2PrepareLlama(t *testing.T) {
	realDir := t.TempDir()
	testutil.StubFile(t, filepath.Join(realDir, "llama-server.exe"))
	linkDir := filepath.Join(t.TempDir(), "llama-link")
	makeJunction(t, linkDir, realDir)

	argv0 := filepath.Join(linkDir, ".", "llama-server.exe")
	rt := config.LlamaRuntimeSpec(argv0, []string{"-ngl", "99", "-np", "1"})
	canonDir, err := config.Canonical(realDir)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Dir != canonDir {
		t.Fatalf("rt.Dir = %q, want %q", rt.Dir, canonDir)
	}

	modelPath := filepath.Join(t.TempDir(), "model.gguf")
	m := config.Model{
		ID:   "qwen",
		Base: "qwen",
		RT:   rt,
		Path: modelPath,
		Args: []string{"-c", "8192"},
	}
	h := Host{
		Port: 18085,
		Environ: []string{
			"PATH=C:\\Windows\\System32",
			"LLAMA_API_KEY=secret",
			"llama_api_key=lower",
			"LLAMA_ARG_HOST=0.0.0.0",
			"llama_arg_port=9999",
			"LLAMA_API_KEY_FILE=keep",
		},
	}

	got, err := Prepare(m, h)
	if err != nil {
		t.Fatalf("Prepare llama: %v", err)
	}
	if got.Exe != argv0 {
		t.Fatalf("Exe = %q, want %q", got.Exe, argv0)
	}
	if got.Dir != canonDir {
		t.Fatalf("Dir = %q, want %q", got.Dir, canonDir)
	}
	wantArgs := []string{"-ngl", "99", "-np", "1", "-c", "8192", "-m", modelPath, "--host", "127.0.0.1", "--port", "18085"}
	if !reflect.DeepEqual(got.Args, wantArgs) {
		t.Fatalf("Args = %q, want %q", got.Args, wantArgs)
	}
	if got.ReadyLoaded {
		t.Fatal("ReadyLoaded must be false for llama")
	}
	wantEnv := []string{"PATH=C:\\Windows\\System32", "LLAMA_API_KEY_FILE=keep"}
	if !reflect.DeepEqual(got.Env, wantEnv) {
		t.Fatalf("Env = %q, want %q", got.Env, wantEnv)
	}

	t.Run("unavailable at catalog build, folder present now (D8)", func(t *testing.T) {
		mUnavail := m
		mUnavail.RT.ID = "llama-main"
		mUnavail.RT.Available = false
		_, err := Prepare(mUnavail, h)
		re := assertPrepareError(t, err, "runtime_unavailable", "")
		wantMsg := `runtime "llama-main" was not available when the models were applied; apply the models file again`
		if re.Message != wantMsg {
			t.Fatalf("message = %q, want %q", re.Message, wantMsg)
		}
	})

	t.Run("junction in Argv0 removed while Dir intact", func(t *testing.T) {
		dirReal := t.TempDir()
		testutil.StubFile(t, filepath.Join(dirReal, "llama-server.exe"))
		jLink := filepath.Join(t.TempDir(), "llama-j")
		makeJunction(t, jLink, dirReal)
		jExe := filepath.Join(jLink, "llama-server.exe")
		jRT := config.LlamaRuntimeSpec(jExe, nil)
		if err := os.Remove(jLink); err != nil {
			t.Fatal(err)
		}
		jm := m
		jm.RT = jRT
		jm.RT.ID = "llama-j"
		_, err := Prepare(jm, h)
		re := assertPrepareError(t, err, "runtime_unavailable", "")
		if !strings.Contains(re.Message, "not found") {
			t.Fatalf("message = %q", re.Message)
		}
	})

	t.Run("exe missing now", func(t *testing.T) {
		if err := os.Remove(filepath.Join(realDir, "llama-server.exe")); err != nil {
			t.Fatal(err)
		}
		mGone := m
		mGone.RT.ID = "llama-main"
		_, err := Prepare(mGone, h)
		re := assertPrepareError(t, err, "runtime_unavailable", "")
		if !strings.HasPrefix(re.Message, `runtime "llama-main" is not available: `) {
			t.Fatalf("message = %q", re.Message)
		}
	})
}

func snapshotTree(t *testing.T, root string) map[string]int64 {
	t.Helper()
	snap := map[string]int64{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			snap[p] = -1
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		snap[p] = fi.ModTime().UnixNano()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// U3 §15.2: Prepare для Strata — командная строка, канонический рабочий каталог, окружение §6.5, junction наружу, неизменность папки рантайма.
func TestU3PrepareStrataEnv(t *testing.T) {
	tmp := t.TempDir()
	rawDir := filepath.Join(tmp, "Strata-QFN")
	testutil.FakeStrata(t, rawDir)
	canonDir, err := config.Canonical(rawDir)
	if err != nil {
		t.Fatal(err)
	}
	canonCurrent, err := config.Canonical(filepath.Join(canonDir, "terminal", "current"))
	if err != nil {
		t.Fatal(err)
	}

	rcPath := filepath.Join(canonDir, "install", "strata-qfn.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))

	runDir := filepath.Join(tmp, "run")
	logDir := filepath.Join(tmp, "logs")
	h := Host{
		Port:      18082,
		RunDir:    runDir,
		LogDir:    logDir,
		LogMaxMiB: 10,
		Environ: []string{
			"PATH=C:\\tools",
			"STRATA_DATA_DIR=C:\\evil",
			"STRATA_COMPONENTS_DIR=C:\\evil\\comp",
			"STRATA_INSTALL_DIR=C:\\evil\\inst",
			"STRATA_HOME=C:\\evil\\home",
			"strata_custom=evil",
			"STRATA_NO_PRESET=0",
			"PYTHONHOME=C:\\evil\\py",
			"pythonpath=C:\\evil\\lib",
			"PYTHONSTARTUP=C:\\evil\\start.py",
			"PYTHONUTF8=0",
			"PYTHONNOUSERSITE=0",
			"LLAMA_API_KEY=secret",
			"LLAMA_ARG_PORT=9999",
		},
	}
	m := config.Model{
		ID:   "qfn",
		Base: "qfn",
		RT: config.RuntimeSpec{
			ID:        "strata-qfn",
			Kind:      kinds.KindStrata,
			Dir:       canonDir,
			Available: true,
		},
		Path: rcPath,
	}

	// Без <dir>\home -> STRATA_HOME отсутствует; папка рантайма не меняется.
	beforeSnap := snapshotTree(t, canonDir)
	got, err := Prepare(m, h)
	if err != nil {
		t.Fatalf("Prepare strata (no home): %v", err)
	}
	afterSnap := snapshotTree(t, canonDir)
	if !reflect.DeepEqual(beforeSnap, afterSnap) {
		t.Fatalf("runtime directory modified by Prepare:\nbefore=%v\nafter=%v", beforeSnap, afterSnap)
	}
	wantExe := filepath.Join(canonDir, "terminal", "current", "python", "python.exe")
	if got.Exe != wantExe {
		t.Fatalf("Exe = %q, want %q", got.Exe, wantExe)
	}
	if got.Dir != canonCurrent {
		t.Fatalf("Dir = %q, want %q", got.Dir, canonCurrent)
	}
	wantCfg := filepath.Join(runDir, "m-71666e", "config.json")
	wantArgs := []string{"-m", "serve.server", "--engine", "strata", "--config", wantCfg, "--host", "127.0.0.1", "--port", "18082", "--parallel", "1"}
	if !reflect.DeepEqual(got.Args, wantArgs) {
		t.Fatalf("Args = %q, want %q", got.Args, wantArgs)
	}
	if !got.ReadyLoaded {
		t.Fatal("ReadyLoaded must be true for strata")
	}

	em := envMap(got.Env)
	for _, removed := range []string{"strata_custom", "PYTHONHOME", "pythonpath", "PYTHONSTARTUP", "LLAMA_API_KEY", "LLAMA_ARG_PORT", "STRATA_HOME"} {
		for k := range em {
			if strings.EqualFold(k, removed) {
				t.Fatalf("env variable %q should be absent, got %q=%q", removed, k, em[k])
			}
		}
	}
	wantSet := map[string]string{
		"PATH":                  "C:\\tools",
		"STRATA_DATA_DIR":       canonDir,
		"STRATA_COMPONENTS_DIR": filepath.Join(canonDir, "components"),
		"STRATA_INSTALL_DIR":    filepath.Join(canonDir, "install"),
		"PYTHONUTF8":            "1",
		"PYTHONNOUSERSITE":      "1",
		"STRATA_NO_PRESET":      "1",
	}
	for k, wv := range wantSet {
		if em[k] != wv {
			t.Fatalf("env %s = %q, want %q", k, em[k], wv)
		}
	}

	// Создаём <dir>\home -> STRATA_HOME должен появиться.
	homeDir := filepath.Join(canonDir, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got2, err := Prepare(m, h)
	if err != nil {
		t.Fatalf("Prepare strata (with home): %v", err)
	}
	em2 := envMap(got2.Env)
	if em2["STRATA_HOME"] != homeDir {
		t.Fatalf("STRATA_HOME = %q, want %q", em2["STRATA_HOME"], homeDir)
	}

	// Junction terminal\current наружу -> отказ runtime_unavailable при каждом Prepare.
	outside := filepath.Join(tmp, "outside")
	testutil.StubFile(t, filepath.Join(outside, "python", "python.exe"))
	testutil.StubFile(t, filepath.Join(outside, "serve", "server.py"))
	curJunction := filepath.Join(canonDir, "terminal", "current")
	if err := os.Remove(curJunction); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, curJunction, outside)
	runDirOutside := filepath.Join(tmp, "run-outside")
	hOutside := h
	hOutside.RunDir = runDirOutside
	_, err = Prepare(m, hOutside)
	re := assertPrepareError(t, err, "runtime_unavailable", "")
	if !strings.HasPrefix(re.Message, `runtime "strata-qfn" is not available: `) {
		t.Fatalf("message = %q", re.Message)
	}
	assertNoFilesInDir(t, runDirOutside)
}

// U4 (AC19, AC39) §15.2: производный конфиг, неизменность исходного run-конфига, удаление ключей и флагов, черновик Qwen4.
func TestU4DerivedConfigFile(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata-Q4")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)

	rcPath := filepath.Join(tmp, "install", "strata-q4.json")
	writeRunConfigObj(t, rcPath, map[string]any{
		"exe":                 "component:strata-engine",
		"tokenizer":           `C:\Strata\tok`,
		"model_name":          "qwen-test",
		"args":                []string{"--batch 4", "--slots=2", "--max-context", "65536", "--kv", "fp16"},
		"user_args":           []string{"--parallel", "2", "--kv=int8"},
		"args_written":        []string{"--max-context", "65536", "--kv", "fp16"},
		"parallel":            4,
		"replicas":            1,
		"layer_split":         []int{1},
		"gpu_order":           []int{0},
		"gpu":                 0,
		"api_key":             "secret",
		"mcp_servers":         map[string]any{"x": map[string]any{}},
		"mcpServers":          map[string]any{"y": map[string]any{}},
		"mcp":                 map[string]any{"timeout_s": 5},
		"before_load_cmd":     "calc.exe",
		"fake":                map[string]any{"loading": "100ms"},
		"unknown_strata_flag": "keep-me",
	})
	origBytes, err := os.ReadFile(rcPath)
	if err != nil {
		t.Fatal(err)
	}

	h := Host{Port: 18090, RunDir: filepath.Join(tmp, "run"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
	m := config.Model{
		ID:   "qwen4",
		Base: "qwen4",
		RT:   config.RuntimeSpec{ID: "strata-q4", Kind: kinds.KindStrata, Dir: canonRT, Available: true},
		Path: rcPath,
		Args: []string{"--max-context", "262144"},
	}

	got, err := Prepare(m, h)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	afterBytes, err := os.ReadFile(rcPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(origBytes, afterBytes) {
		t.Fatal("source run-config was modified")
	}

	derivedBytes, err := os.ReadFile(got.Derived)
	if err != nil {
		t.Fatal(err)
	}
	var derived map[string]any
	if err := json.Unmarshal(derivedBytes, &derived); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"user_args", "args_written", "parallel", "replicas", "layer_split", "gpu_order", "api_key", "mcp_servers", "mcpServers", "mcp", "before_load_cmd"} {
		if _, ok := derived[removed]; ok {
			t.Fatalf("derived config must not contain %q", removed)
		}
	}
	if derived["host"] != "127.0.0.1" || int(derived["port"].(float64)) != 18090 || derived["open_browser"] != false {
		t.Fatalf("derived transport keys: %+v", derived)
	}
	if derived["log"] != EngineLogPath(h, m.ID) {
		t.Fatalf("derived log = %v, want %q", derived["log"], EngineLogPath(h, m.ID))
	}
	if !reflect.DeepEqual(derived["aliases"], []any{"qwen4"}) {
		t.Fatalf("derived aliases = %v", derived["aliases"])
	}
	if derived["unknown_strata_flag"] != "keep-me" {
		t.Fatalf("unknown key lost: %v", derived["unknown_strata_flag"])
	}
	argsRaw, _ := derived["args"].([]any)
	var gotArgs []string
	for _, a := range argsRaw {
		gotArgs = append(gotArgs, a.(string))
	}
	for _, forbidden := range []string{"--batch", "--slots", "--parallel"} {
		for _, a := range gotArgs {
			if strings.HasPrefix(a, forbidden) {
				t.Fatalf("derived args contains %q: %q", forbidden, gotArgs)
			}
		}
	}
	if !reflect.DeepEqual(gotArgs, []string{"--kv", "int8", "--max-context", "262144"}) {
		t.Fatalf("derived args = %q", gotArgs)
	}
	if got.Source != rcPath || !slices.Equal(got.Overridden, []string{"--max-context"}) {
		t.Fatalf("Launch metadata: source=%q overridden=%q dropped=%q", got.Source, got.Overridden, got.Dropped)
	}
	if !slices.Contains(got.Dropped, "user_args") || !slices.Contains(got.Dropped, "--batch") || !slices.Contains(got.Dropped, "--slots") {
		t.Fatalf("dropped = %q", got.Dropped)
	}

	t.Run("AC39 qwen4_mtp_spec and draft refusals", func(t *testing.T) {
		mtpDir := filepath.Join(tmp, "mtp-layer")
		testutil.StubFile(t, filepath.Join(mtpDir, "dense.bin"))
		q4RC := filepath.Join(tmp, "install", "strata-qwen4-draft.json")
		writeRunConfigObj(t, q4RC, map[string]any{
			"exe":            "component:strata-q4-lite",
			"arch":           "qwen4exp_q4_lite",
			"tokenizer":      `C:\Strata\tok`,
			"model_name":     "qwen4-35b-a3b-ud-q4_k_xl",
			"args":           []string{"--spec", "2", "--max-context", "262144"},
			"qwen4_mtp":      mtpDir,
			"qwen4_mtp_mode": "on",
			"qwen4_mtp_spec": 3,
		})
		qm := config.Model{
			ID:   "qwen4-spec4",
			Base: "qwen4",
			RT:   m.RT,
			Path: q4RC,
			Args: []string{"--spec", "4"},
		}
		qh := Host{Port: 18090, RunDir: filepath.Join(tmp, "run-q4"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
		l, err := Prepare(qm, qh)
		if err != nil {
			t.Fatalf("Prepare qwen4 spec 4: %v", err)
		}
		b, err := os.ReadFile(l.Derived)
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		if int(d["qwen4_mtp_spec"].(float64)) != 4 {
			t.Fatalf("qwen4_mtp_spec = %v, want 4", d["qwen4_mtp_spec"])
		}
		var dArgs []string
		for _, a := range d["args"].([]any) {
			dArgs = append(dArgs, a.(string))
		}
		if idx := slices.Index(dArgs, "--spec"); idx < 0 || idx+1 >= len(dArgs) || dArgs[idx+1] != "4" {
			t.Fatalf("expected --spec 4 in derived args, got %q", dArgs)
		}

		// Отказ при отсутствии dense.bin.
		if err := os.Remove(filepath.Join(mtpDir, "dense.bin")); err != nil {
			t.Fatal(err)
		}
		qhNoDense := Host{Port: 18090, RunDir: filepath.Join(tmp, "run-nodense"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
		_, err = Prepare(qm, qhNoDense)
		assertPrepareError(t, err, "prepare", "--spec")
		assertNoFilesInDir(t, qhNoDense.RunDir)

		// Отказ при существующем qwen4_loop.
		testutil.StubFile(t, filepath.Join(mtpDir, "dense.bin"))
		loopFile := filepath.Join(tmp, "loop.bin")
		testutil.StubFile(t, loopFile)
		writeRunConfigObj(t, q4RC, map[string]any{
			"exe":            "component:strata-q4-lite",
			"arch":           "qwen4exp_q4_lite",
			"tokenizer":      `C:\Strata\tok`,
			"model_name":     "qwen4-35b-a3b-ud-q4_k_xl",
			"args":           []string{"--spec", "2"},
			"qwen4_mtp":      mtpDir,
			"qwen4_mtp_mode": "on",
			"qwen4_loop":     loopFile,
		})
		qhLoop := Host{Port: 18090, RunDir: filepath.Join(tmp, "run-loop"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
		_, err = Prepare(qm, qhLoop)
		assertPrepareError(t, err, "prepare", "--spec")
		assertNoFilesInDir(t, qhLoop.RunDir)
	})
}

// U6 §15.2: изменение run-конфига на диске подхватывается при следующем Prepare, а --max-context модели сохраняется.
func TestU6RunConfigChanged(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)

	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536", "--prefill", "1024"}, nil))
	h := Host{Port: 18091, RunDir: filepath.Join(tmp, "run"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
	m := config.Model{
		ID:   "m",
		Base: "m",
		RT:   config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true},
		Path: rcPath,
		Args: []string{"--max-context", "262144"},
	}

	l1, err := Prepare(m, h)
	if err != nil {
		t.Fatal(err)
	}
	readArgs := func(p string) []string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Args []string `json:"args"`
		}
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		return d.Args
	}
	if args := readArgs(l1.Derived); !reflect.DeepEqual(args, []string{"--prefill", "1024", "--max-context", "262144"}) {
		t.Fatalf("first derived args = %q", args)
	}

	// Имитация ручного strata launch: изменил run-конфиг на диске.
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "131072", "--prefill", "2048"}, nil))
	l2, err := Prepare(m, h)
	if err != nil {
		t.Fatal(err)
	}
	if args := readArgs(l2.Derived); !reflect.DeepEqual(args, []string{"--prefill", "2048", "--max-context", "262144"}) {
		t.Fatalf("second derived args = %q", args)
	}

	// Испорченный или удалённый run-конфиг -> ошибка prepare.
	if err := os.WriteFile(rcPath, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(m, h); err == nil {
		t.Fatal("expected prepare error on broken json")
	} else {
		assertPrepareError(t, err, "prepare", "")
	}
}

// U7 (AC21) §15.2: ключи каталога run (A/a, CON, x/x.shared-settings, x.), изоляция файлов, name.txt, удаление shared-settings, ротация журнала, отказы пути.
func TestU7RunDirKeys(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)

	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))

	runDir := filepath.Join(tmp, "run")
	logDir := filepath.Join(tmp, "logs")
	h := Host{Port: 18092, RunDir: runDir, LogDir: logDir, LogMaxMiB: 1}
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}

	wantKeys := map[string]string{
		"A":                 "m-41",
		"a":                 "m-61",
		"CON":               "m-434f4e",
		"x":                 "m-78",
		"x.shared-settings": "m-782e7368617265642d73657474696e6773",
		"x.":                "m-782e",
	}
	for name, wantKey := range wantKeys {
		if gotKey := RunKey(name); gotKey != wantKey {
			t.Fatalf("RunKey(%q) = %q, want %q", name, gotKey, wantKey)
		}
	}

	// Создаём shared-settings у x и x.shared-settings, чтобы убедиться, что подготовка одного не трогает другое.
	xSub := filepath.Join(runDir, RunKey("x"))
	xsSub := filepath.Join(runDir, RunKey("x.shared-settings"))
	xShared := filepath.Join(xSub, "config.shared-settings.json")
	xsShared := filepath.Join(xsSub, "config.shared-settings.json")
	// Прошлые запуски x и x.shared-settings хостом; файлы настроек затем ведёт сервер Strata (§6.2).
	for _, name := range []string{"x", "x.shared-settings"} {
		if _, err := Prepare(config.Model{ID: name, Base: "x", RT: rt, Path: rcPath}, h); err != nil {
			t.Fatalf("first Prepare %q: %v", name, err)
		}
	}
	if err := os.WriteFile(xShared, []byte(`{"keep":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(xsShared, []byte(`{"drop":"xs"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	lXS, err := Prepare(config.Model{ID: "x.shared-settings", Base: "x", RT: rt, Path: rcPath}, h)
	if err != nil {
		t.Fatalf("Prepare x.shared-settings: %v", err)
	}
	if lXS.Derived != filepath.Join(xsSub, "config.json") {
		t.Fatalf("Derived = %q", lXS.Derived)
	}
	if _, err := os.Stat(xsShared); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("own shared-settings must be removed: %v", err)
	}
	if b, err := os.ReadFile(xShared); err != nil || string(b) != `{"keep":"x"}` {
		t.Fatalf("x's shared-settings was modified or deleted: %v %q", err, b)
	}
	if b, err := os.ReadFile(filepath.Join(xsSub, "name.txt")); err != nil || string(b) != "x.shared-settings" {
		t.Fatalf("name.txt = %q, err = %v", b, err)
	}

	// Теперь готовим остальные имена и проверяем отсутствие .bak и изоляцию.
	for _, name := range []string{"A", "a", "CON", "x", "x."} {
		l, err := Prepare(config.Model{ID: name, Base: name, RT: rt, Path: rcPath}, h)
		if err != nil {
			t.Fatalf("Prepare %q: %v", name, err)
		}
		sub := filepath.Join(runDir, RunKey(name))
		if l.Derived != filepath.Join(sub, "config.json") {
			t.Fatalf("Derived for %q = %q", name, l.Derived)
		}
		nameBytes, err := os.ReadFile(filepath.Join(sub, "name.txt"))
		if err != nil || string(nameBytes) != name {
			t.Fatalf("name.txt for %q = %q, err = %v", name, nameBytes, err)
		}
		ents, err := os.ReadDir(sub)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if strings.Contains(e.Name(), ".bak") || strings.Contains(e.Name(), ".tmp") {
				t.Fatalf("unexpected file %q in %s", e.Name(), sub)
			}
		}
	}
	if _, err := os.Stat(xShared); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("x's own shared-settings must be removed after Prepare(x): %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(xsSub, "name.txt")); err != nil || string(b) != "x.shared-settings" {
		t.Fatalf("x.shared-settings name.txt changed: %v %q", err, b)
	}

	// Ротация журнала движка при превышении logging.max_size_mib.
	engLog := EngineLogPath(h, "A")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(engLog+".1", []byte("old-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, (1<<20)+10)
	if err := os.WriteFile(engLog, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}, h); err != nil {
		t.Fatalf("Prepare A with log rotation: %v", err)
	}
	if _, err := os.Stat(engLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized engine log must be moved to .1: %v", err)
	}
	if b, err := os.ReadFile(engLog + ".1"); err != nil || len(b) != len(big) {
		t.Fatalf(".1 size = %d, err = %v", len(b), err)
	}

	// Недоступный каталог run -> prepare.
	badRun := filepath.Join(tmp, "run-is-a-file")
	testutil.StubFile(t, badRun)
	_, err = Prepare(config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}, Host{Port: 18092, RunDir: badRun, LogDir: logDir, LogMaxMiB: 1})
	assertPrepareError(t, err, "prepare", "")

	// Путь к config.shared-settings.json >= 260 символов -> prepare.
	longName := strings.Repeat("n", 64) // ключ 2 + 128 = 130 символов
	// Итоговая длина: len(longRunDir) + 1 + 130 + 1 + len("config.shared-settings.json")(27) >= 260
	padLen := 260 - len(tmp) - 1 - len(RunKey(longName)) - 1 - len("config.shared-settings.json") - 1
	if padLen < 1 {
		padLen = 1
	}
	longRunDir := filepath.Join(tmp, strings.Repeat("d", padLen))
	_, err = Prepare(config.Model{ID: longName, Base: longName, RT: rt, Path: rcPath}, Host{Port: 18092, RunDir: longRunDir, LogDir: logDir, LogMaxMiB: 1})
	assertPrepareError(t, err, "prepare", "")
	assertNoFilesInDir(t, longRunDir)

	// Q3: junction на подкаталог другого имени в run -> отказ prepare, чужие файлы целы.
	t.Run("junction subdir rejected without touching target", func(t *testing.T) {
		jRun := filepath.Join(t.TempDir(), "run")
		targetSub := filepath.Join(jRun, RunKey("other"))
		if err := os.MkdirAll(targetSub, 0o755); err != nil {
			t.Fatal(err)
		}
		tShared := filepath.Join(targetSub, "config.shared-settings.json")
		tCfg := filepath.Join(targetSub, "config.json")
		tName := filepath.Join(targetSub, "name.txt")
		if err := os.WriteFile(tShared, []byte(`{"keep":"shared"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tCfg, []byte(`{"keep":"cfg"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tName, []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		makeJunction(t, filepath.Join(jRun, RunKey("a")), targetSub)

		_, err := Prepare(config.Model{ID: "a", Base: "a", RT: rt, Path: rcPath}, Host{Port: 18092, RunDir: jRun, LogDir: logDir, LogMaxMiB: 1})
		assertPrepareError(t, err, "prepare", "")
		if b, err := os.ReadFile(tShared); err != nil || string(b) != `{"keep":"shared"}` {
			t.Fatalf("target shared-settings modified: %v %q", err, b)
		}
		if b, err := os.ReadFile(tCfg); err != nil || string(b) != `{"keep":"cfg"}` {
			t.Fatalf("target config.json modified: %v %q", err, b)
		}
		if b, err := os.ReadFile(tName); err != nil || string(b) != "other" {
			t.Fatalf("target name.txt modified: %v %q", err, b)
		}
	})

	// Q10: весь каталог run является junction на рабочий каталог другой установки -> отказ prepare, чужие файлы целы.
	t.Run("junction run root rejected without touching target", func(t *testing.T) {
		otherHostRun := filepath.Join(t.TempDir(), "other-host", "run")
		otherSub := filepath.Join(otherHostRun, RunKey("a"))
		if err := os.MkdirAll(otherSub, 0o755); err != nil {
			t.Fatal(err)
		}
		oShared := filepath.Join(otherSub, "config.shared-settings.json")
		oCfg := filepath.Join(otherSub, "config.json")
		oName := filepath.Join(otherSub, "name.txt")
		if err := os.WriteFile(oShared, []byte(`{"other":"shared"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oCfg, []byte(`{"other":"cfg"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oName, []byte("a-other"), 0o600); err != nil {
			t.Fatal(err)
		}
		hostRun := filepath.Join(t.TempDir(), "host", "run")
		makeJunction(t, hostRun, otherHostRun)

		_, err := Prepare(config.Model{ID: "a", Base: "a", RT: rt, Path: rcPath}, Host{Port: 18092, RunDir: hostRun, LogDir: logDir, LogMaxMiB: 1})
		assertPrepareError(t, err, "prepare", "")
		if b, err := os.ReadFile(oShared); err != nil || string(b) != `{"other":"shared"}` {
			t.Fatalf("other host shared-settings modified: %v %q", err, b)
		}
		if b, err := os.ReadFile(oCfg); err != nil || string(b) != `{"other":"cfg"}` {
			t.Fatalf("other host config.json modified: %v %q", err, b)
		}
		if b, err := os.ReadFile(oName); err != nil || string(b) != "a-other" {
			t.Fatalf("other host name.txt modified: %v %q", err, b)
		}
	})

	// R11: locallm.yaml в корне тома (D:\locallm.yaml -> D:\run) не должен получать отказ после создания каталога.
	t.Run("volume root run directory accepted", func(t *testing.T) {
		vol := filepath.VolumeName(tmp) + string(filepath.Separator)
		if got := HostFrom(&config.Config{Path: filepath.Join(vol, "locallm.yaml")}).RunDir; got != filepath.Join(vol, "run") {
			t.Fatalf("HostFrom volume root RunDir = %q, want %q", got, filepath.Join(vol, "run"))
		}
		ents, err := os.ReadDir(vol)
		if err != nil {
			t.Skipf("cannot list volume root %s: %v", vol, err)
		}
		var volChild string
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(vol, e.Name())
			if fi, err := os.Lstat(p); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				if _, err := os.Stat(p); err == nil {
					volChild = p
					break
				}
			}
		}
		if volChild == "" {
			t.Skipf("no accessible non-reparse dir directly under %s", vol)
		}
		sub := filepath.Join(volChild, "m-61")
		if err := checkRunBoundary(volChild, sub); err != nil {
			t.Fatalf("checkRunBoundary on volume-root child %q failed: %v", volChild, err)
		}
	})

	// Q5 / R1: порог 260 символов считается в единицах UTF-16, а не в байтах UTF-8.
	t.Run("utf16 path limit with unicode", func(t *testing.T) {
		// Кириллица: 1 руна = 2 байта UTF-8 = 1 единица UTF-16.
		// Берём sharedPath длиной 220 единиц UTF-16 (> 260 байт UTF-8).
		const fixedSuffix = 1 + 4 + 1 + 27 // "\" + "m-61" + "\" + "config.shared-settings.json" = 33
		baseLen := len([]rune(tmp)) + 1    // tmp + "\" (всё ASCII)
		cyrCount := 220 - baseLen - fixedSuffix
		if cyrCount < 60 {
			cyrCount = 60
		}
		uRunDir := filepath.Join(tmp, strings.Repeat("я", cyrCount))
		sharedUTF8Len := len(filepath.Join(uRunDir, RunKey("a"), "config.shared-settings.json"))
		if sharedUTF8Len < 260 {
			t.Fatalf("test setup: want UTF-8 len >= 260, got %d", sharedUTF8Len)
		}
		if _, err := Prepare(config.Model{ID: "a", Base: "a", RT: rt, Path: rcPath}, Host{Port: 18092, RunDir: uRunDir, LogDir: logDir, LogMaxMiB: 1}); err != nil {
			t.Fatalf("Prepare with UTF-16 len < 260 (UTF-8 len %d) failed: %v", sharedUTF8Len, err)
		}
	})

	// Q11: путь shared-settings ровно 259 единиц UTF-16 (допустимый максимум) — временные файлы атомарной записи
	// и .bak длиннее MAX_PATH. Подготовка проходит и без opt-in длинных путей у процесса (бит PEB снят на время
	// подтеста: на машине с LongPathsEnabled=1 Go включает его сам).
	t.Run("shared-settings path of 259 UTF-16 units without long path opt-in", func(t *testing.T) {
		peb := windows.RtlGetCurrentPeb()
		const longPathAware = 0x80
		if peb.BitField&longPathAware != 0 {
			peb.BitField &^= longPathAware
			t.Cleanup(func() { peb.BitField |= longPathAware })
		}
		base := t.TempDir()
		const tail = 1 + 4 + 1 + 27 // "\" + "m-61" + "\" + "config.shared-settings.json"
		pad := 259 - len(utf16.Encode([]rune(base))) - 1 - tail
		if pad < 1 {
			t.Skipf("temp dir %q too long", base)
		}
		lRunDir := filepath.Join(base, strings.Repeat("d", pad))
		lShared := filepath.Join(lRunDir, RunKey("a"), "config.shared-settings.json")
		if n := len(utf16.Encode([]rune(lShared))); n != 259 {
			t.Fatalf("test setup: shared-settings path is %d UTF-16 units, want 259", n)
		}
		lh := Host{Port: 18092, RunDir: lRunDir, LogDir: filepath.Join(base, "logs"), LogMaxMiB: 1}
		l, err := Prepare(config.Model{ID: "a", Base: "a", RT: rt, Path: rcPath}, lh)
		if err != nil {
			t.Fatalf("Prepare with 259-unit shared-settings path: %v", err)
		}
		sub := filepath.Dir(lShared)
		if b, err := os.ReadFile(filepath.Join(sub, "name.txt")); err != nil || string(b) != "a" {
			t.Fatalf("name.txt = %q, err = %v", b, err)
		}
		if _, err := os.Stat(l.Derived); err != nil {
			t.Fatalf("derived config.json: %v", err)
		}
		if _, err := os.Stat(filepath.Join(sub, hostFilesName)); err != nil {
			t.Fatalf("%s: %v", hostFilesName, err)
		}
		// Повторный запуск: shared-settings от сервера удаляется, правленый вручную config.json уходит в .bak.
		if err := os.WriteFile(lShared, []byte(`{"strata":"page"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.Derived, []byte(`{"edited":"by hand"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		l2, err := Prepare(config.Model{ID: "a", Base: "a", RT: rt, Path: rcPath}, lh)
		if err != nil {
			t.Fatalf("second Prepare with 259-unit shared-settings path: %v", err)
		}
		if len(l2.Preserved) != 1 {
			t.Fatalf("Preserved %q, want the edited config.json", l2.Preserved)
		}
		if _, err := os.Stat(lShared); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shared-settings must be removed: %v", err)
		}
		f, err := os.Open(`\\?\` + sub)
		if err != nil {
			t.Fatal(err)
		}
		names, err := f.Readdirnames(-1)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if strings.Contains(n, ".tmp-") {
				t.Fatalf("temporary file %q left in %s", n, sub)
			}
		}
	})
}

// Q1 (AC21): исходный run-конфиг внутри дерева run (config.json или config.shared-settings.json, в т.ч. через
// junction или другой регистр) получает отказ prepare без перезаписи/удаления исходников и без записи в run.
func TestU7SourceRunConfigInsideRunRefused(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}

	for _, tc := range []struct {
		name     string
		fileName string
		viaLink  bool
		hardLink bool
		upperRun bool
		viaSMB   bool
	}{
		{"config.json", "config.json", false, false, false, false},
		{"config.shared-settings.json", "config.shared-settings.json", false, false, false, false},
		{"config.json case mismatch", "config.json", false, false, true, false},
		{"config.json via junction", "config.json", true, false, false, false},
		{"config.shared-settings.json via junction", "config.shared-settings.json", true, false, false, false},
		{"config.json via hard link", "config.json", false, true, false, false},
		{"config.shared-settings.json via hard link", "config.shared-settings.json", false, true, false, false},
		{"config.json via SMB share", "config.json", false, false, false, true},
		{"config.shared-settings.json via SMB share", "config.shared-settings.json", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caseDir := t.TempDir()
			runDir := filepath.Join(caseDir, "run")
			subDir := filepath.Join(runDir, RunKey("A"))
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}
			cfgFile := filepath.Join(subDir, "config.json")
			sharedFile := filepath.Join(subDir, "config.shared-settings.json")
			cfgBytes, err := json.MarshalIndent(baseRunConfig([]string{"--max-context", "65536"}, nil), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			sharedBytes, err := json.MarshalIndent(baseRunConfig([]string{"--max-context", "65536"}, map[string]any{"user_marker": "keep-me"}), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgFile, cfgBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sharedFile, sharedBytes, 0o600); err != nil {
				t.Fatal(err)
			}

			srcPath := filepath.Join(subDir, tc.fileName)
			if tc.viaLink {
				link := filepath.Join(caseDir, "alias-dir")
				makeJunction(t, link, subDir)
				srcPath = filepath.Join(link, tc.fileName)
			}
			if tc.hardLink {
				alias := filepath.Join(caseDir, "outside-"+tc.fileName)
				if err := os.Link(srcPath, alias); err != nil {
					t.Fatal(err)
				}
				srcPath = alias
			}
			if tc.viaSMB {
				vol := filepath.VolumeName(srcPath)
				if len(vol) != 2 || vol[1] != ':' {
					t.Skipf("non-drive path %q", srcPath)
				}
				unc := `\\localhost\` + strings.Replace(srcPath, ":", "$", 1)
				if _, err := os.Stat(unc); err != nil {
					t.Skipf("no access to the administrative share: %v", err)
				}
				srcPath = unc
			}
			hostRun := runDir
			if tc.upperRun {
				hostRun = filepath.Join(caseDir, "RUN")
			}

			logDir := filepath.Join(caseDir, "logs")
			_, err = Prepare(config.Model{ID: "A", Base: "A", RT: rt, Path: srcPath}, Host{
				Port: 18092, RunDir: hostRun, LogDir: logDir, LogMaxMiB: 1,
			})
			assertPrepareError(t, err, "prepare", "")

			wantSrc := cfgBytes
			if tc.fileName == "config.shared-settings.json" {
				wantSrc = sharedBytes
			}
			gotSrc, err := os.ReadFile(srcPath)
			if err != nil || !slices.Equal(gotSrc, wantSrc) {
				t.Fatalf("source %s modified or missing: err=%v got=%q", srcPath, err, gotSrc)
			}
			gotCfg, err := os.ReadFile(cfgFile)
			if err != nil || !slices.Equal(gotCfg, cfgBytes) {
				t.Fatalf("config.json modified or missing: err=%v got=%q", err, gotCfg)
			}
			gotShared, err := os.ReadFile(sharedFile)
			if err != nil || !slices.Equal(gotShared, sharedBytes) {
				t.Fatalf("config.shared-settings.json modified or missing: err=%v got=%q", err, gotShared)
			}
			ents, err := os.ReadDir(subDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(ents) != 2 {
				t.Fatalf("unexpected entries written to %s: %d", subDir, len(ents))
			}
			if _, err := os.Stat(logDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("logDir must not be created on refusal: %v", err)
			}
		})
	}

	// Правило владения (F11, Sol R4): хост не уничтожает в run\<ключ>\ файл, который он сам не записал. Чужие
	// config.json, name.txt и config.shared-settings.json (например, исходники модели A в run\m-<ключ B>\, отклонённые
	// каталогом или оставшиеся от другой установки) переименовываются в <имя>.user-<UTC>.bak, о каждом есть запись
	// в Launch.Preserved, и запуск B продолжается.
	t.Run("foreign files in run subdir preserved as bak", func(t *testing.T) {
		caseDir := t.TempDir()
		runDir := filepath.Join(caseDir, "run")
		subB := filepath.Join(runDir, RunKey("B"))
		if err := os.MkdirAll(subB, 0o755); err != nil {
			t.Fatal(err)
		}
		bSrc := filepath.Join(caseDir, "install", "b.json")
		writeRunConfigObj(t, bSrc, baseRunConfig([]string{"--max-context", "8192"}, nil))
		foreign := map[string][]byte{}
		for _, n := range []string{"config.json", "config.shared-settings.json", "name.txt"} {
			b, err := json.MarshalIndent(baseRunConfig([]string{"--max-context", "65536"}, map[string]any{"user_marker": "keep-A-" + n}), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(subB, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
			foreign[n] = b
		}
		l, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1})
		if err != nil {
			t.Fatalf("Prepare B: %v", err)
		}
		if len(l.Preserved) != 3 {
			t.Fatalf("Preserved = %q, want 3 entries", l.Preserved)
		}
		for _, n := range []string{"config.json", "config.shared-settings.json", "name.txt"} {
			baks, _ := filepath.Glob(filepath.Join(subB, n+".user-*.bak"))
			if len(baks) != 1 {
				t.Fatalf("%s: backups %q, want 1", n, baks)
			}
			if !slices.Contains(l.Preserved, baks[0]) {
				t.Fatalf("%s: backup %q not in Preserved %q", n, baks[0], l.Preserved)
			}
			if !regexp.MustCompile(`^` + regexp.QuoteMeta(n) + `\.user-\d{8}T\d{6}Z(-\d+)?\.bak$`).MatchString(filepath.Base(baks[0])) {
				t.Fatalf("backup name %q", filepath.Base(baks[0]))
			}
			if got, err := os.ReadFile(baks[0]); err != nil || !slices.Equal(got, foreign[n]) {
				t.Fatalf("%s: backup content differs: err=%v", n, err)
			}
		}
		if _, err := os.Stat(filepath.Join(subB, "config.shared-settings.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shared-settings must be gone before launch: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(subB, "name.txt")); err != nil || string(b) != "B" {
			t.Fatalf("name.txt = %q, err = %v", b, err)
		}
		var d map[string]any
		if b, err := os.ReadFile(l.Derived); err != nil || json.Unmarshal(b, &d) != nil || d["user_marker"] != nil {
			t.Fatalf("derived config.json not written for B: err=%v %v", err, d)
		}

		// Повторная подготовка B: свои файлы хоста перезаписываются без новых .bak, прежние .bak целы.
		if err := os.WriteFile(filepath.Join(subB, "config.shared-settings.json"), []byte(`{"strata":"page"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		l2, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc, Args: []string{"--max-context", "4096"}}, Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1})
		if err != nil {
			t.Fatalf("Prepare B again: %v", err)
		}
		if len(l2.Preserved) != 0 {
			t.Fatalf("own host files preserved: %q", l2.Preserved)
		}
		all, _ := filepath.Glob(filepath.Join(subB, "*.bak"))
		if len(all) != 3 {
			t.Fatalf("backups after second launch %q, want 3", all)
		}
		if _, err := os.Stat(filepath.Join(subB, "config.shared-settings.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Strata shared-settings must be deleted: %v", err)
		}
		if b, err := os.ReadFile(l2.Derived); err != nil || !strings.Contains(string(b), `"4096"`) {
			t.Fatalf("derived config.json not overwritten: err=%v %s", err, b)
		}

		// Ручная правка производного config.json — снова чужой файл: .bak, а не перезапись.
		edited := []byte(`{"edited":"by hand"}`)
		if err := os.WriteFile(l2.Derived, edited, 0o600); err != nil {
			t.Fatal(err)
		}
		l3, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1})
		if err != nil {
			t.Fatalf("Prepare B third: %v", err)
		}
		if len(l3.Preserved) != 1 {
			t.Fatalf("Preserved %q, want the edited config.json", l3.Preserved)
		}
		if got, err := os.ReadFile(l3.Preserved[0]); err != nil || !slices.Equal(got, edited) {
			t.Fatalf("edited config.json backup differs: err=%v", err)
		}
	})

	t.Run("shared-settings copied in after launch preserved", func(t *testing.T) {
		caseDir := t.TempDir()
		runDir := filepath.Join(caseDir, "run")
		bSrc := filepath.Join(caseDir, "install", "b.json")
		writeRunConfigObj(t, bSrc, baseRunConfig([]string{"--max-context", "8192"}, nil))
		h := Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1}
		if _, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, h); err != nil {
			t.Fatal(err)
		}
		// Файл, скопированный после запуска, сохраняет прежнее время изменения (как при копировании в Проводнике).
		shared := filepath.Join(runDir, RunKey("B"), "config.shared-settings.json")
		src := []byte(`{"source":"A"}`)
		if err := os.WriteFile(shared, src, 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(shared, old, old); err != nil {
			t.Fatal(err)
		}
		l, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, h)
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Preserved) != 1 {
			t.Fatalf("Preserved %q", l.Preserved)
		}
		if got, err := os.ReadFile(l.Preserved[0]); err != nil || !slices.Equal(got, src) {
			t.Fatalf("backup differs: err=%v", err)
		}
	})

	// R1: испорченный locallm-host.json — не сведения хоста: он и отличающийся config.json уходят в .bak байт в байт.
	t.Run("corrupted host marker preserved as bak", func(t *testing.T) {
		caseDir := t.TempDir()
		runDir := filepath.Join(caseDir, "run")
		subB := filepath.Join(runDir, RunKey("B"))
		bSrc := filepath.Join(caseDir, "install", "b.json")
		writeRunConfigObj(t, bSrc, baseRunConfig([]string{"--max-context", "8192"}, nil))
		h := Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1}
		if _, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, h); err != nil {
			t.Fatal(err)
		}
		foreign := map[string][]byte{
			hostFilesName: []byte(`{"config.json": broken`),
			"config.json": []byte(`{"foreign":"config"}`),
		}
		for n, b := range foreign {
			if err := os.WriteFile(filepath.Join(subB, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		l, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, h)
		if err != nil {
			t.Fatalf("Prepare with corrupted marker: %v", err)
		}
		if len(l.Preserved) != 2 {
			t.Fatalf("Preserved = %q, want 2 entries", l.Preserved)
		}
		for n, want := range foreign {
			baks, _ := filepath.Glob(filepath.Join(subB, n+".user-*.bak"))
			if len(baks) != 1 || !slices.Contains(l.Preserved, baks[0]) {
				t.Fatalf("%s: backups %q, Preserved %q", n, baks, l.Preserved)
			}
			if got, err := os.ReadFile(baks[0]); err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s: backup content differs: err=%v got=%q", n, err, got)
			}
		}
		if hf, ok := readHostFiles(filepath.Join(subB, hostFilesName)); !ok || hf == nil {
			t.Fatalf("%s not rewritten by host", hostFilesName)
		}
	})

	t.Run("existing bak never overwritten", func(t *testing.T) {
		caseDir := t.TempDir()
		runDir := filepath.Join(caseDir, "run")
		subB := filepath.Join(runDir, RunKey("B"))
		bSrc := filepath.Join(caseDir, "install", "b.json")
		writeRunConfigObj(t, bSrc, baseRunConfig([]string{"--max-context", "8192"}, nil))
		if err := os.MkdirAll(subB, 0o755); err != nil {
			t.Fatal(err)
		}
		h := Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(caseDir, "logs"), LogMaxMiB: 1}
		var baks []string
		for i := range 3 {
			body := []byte(fmt.Sprintf(`{"foreign":%d}`, i))
			if err := os.WriteFile(filepath.Join(subB, "config.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			l, err := Prepare(config.Model{ID: "B", Base: "B", RT: rt, Path: bSrc}, h)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range l.Preserved {
				if strings.HasPrefix(filepath.Base(p), "config.json.") {
					got = append(got, p)
				}
			}
			if len(got) != 1 || slices.Contains(baks, got[0]) {
				t.Fatalf("round %d: Preserved %q, earlier %q", i, l.Preserved, baks)
			}
			if b, err := os.ReadFile(got[0]); err != nil || !slices.Equal(b, body) {
				t.Fatalf("round %d: backup differs", i)
			}
			baks = append(baks, got[0])
		}
		for i, p := range baks {
			if b, err := os.ReadFile(p); err != nil || string(b) != fmt.Sprintf(`{"foreign":%d}`, i) {
				t.Fatalf("backup %s overwritten: %q %v", p, b, err)
			}
		}
	})
}

// U9 (AC20) §15.2: отказы топологии §6.3 не создают файлов в каталоге run.
func TestU9RefusalWritesNothing(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}

	cases := []struct {
		name    string
		extra   map[string]any
		wantKey string
	}{
		{"gpu list", map[string]any{"gpu": []int{0, 1}}, "gpu"},
		{"gpu string", map[string]any{"gpu": "0,1"}, "gpu"},
		{"gpu_roles", map[string]any{"gpu_roles": map[string]any{"0": "main"}}, "gpu_roles"},
		{"gpu_none", map[string]any{"gpu_none": true}, "gpu_none"},
		{"split_serve", map[string]any{"split_serve": map[string]any{"prefill_gpu": 0}}, "split_serve"},
		{"split_engine_note", map[string]any{"split_engine_note": "note"}, "split_engine_note"},
		{"replicas", map[string]any{"replicas": 2}, "replicas"},
		{"env card", map[string]any{"env": map[string]any{"CUDA_VISIBLE_DEVICES": "0,1"}}, "env.CUDA_VISIBLE_DEVICES"},
		{"vision card mismatch", map[string]any{"gpu": 0, "vision": map[string]any{"gpu": true, "cuda_device": 1}}, "vision.cuda_device"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rcPath := filepath.Join(t.TempDir(), "strata-bad.json")
			writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, tc.extra))
			runDir := filepath.Join(t.TempDir(), "run")
			h := Host{Port: 18093, RunDir: runDir, LogDir: t.TempDir(), LogMaxMiB: 10}
			_, err := Prepare(config.Model{ID: "m", Base: "m", RT: rt, Path: rcPath}, h)
			assertPrepareError(t, err, "prepare", tc.wantKey)
			assertNoFilesInDir(t, runDir)
		})
	}
}

// U9 (AC34, AC41) §15.2: многокарточные флаги (в том числе одним элементом в user_args) и нумерация карт AMD через Prepare.
func TestU9PrepareFlagsAndCards(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}

	// AC34: три входа U9 с флагами, включая "--expert-cache-device1=auto" одним элементом в user_args.
	for _, tc := range []struct {
		name    string
		args    []string
		extra   map[string]any
		wantKey string
	}{
		{"peer-device", []string{"--peer-device", "1"}, nil, "--peer-device"},
		{"expert-cache-device1 in user_args", []string{"--max-context", "65536"}, map[string]any{"user_args": []string{"--expert-cache-device1=auto"}}, "--expert-cache-device1"},
		{"layer-split", []string{"--layer-split", "24"}, nil, "--layer-split"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rcPath := filepath.Join(t.TempDir(), "strata-flag.json")
			writeRunConfigObj(t, rcPath, baseRunConfig(tc.args, tc.extra))
			runDir := filepath.Join(t.TempDir(), "run")
			_, err := Prepare(config.Model{ID: "m", Base: "m", RT: rt, Path: rcPath}, Host{Port: 18094, RunDir: runDir, LogDir: t.TempDir(), LogMaxMiB: 10})
			assertPrepareError(t, err, "prepare", tc.wantKey)
			assertNoFilesInDir(t, runDir)
		})
	}

	// AC41: backend: hip, gpu: 0, hip_ordinal: 1, vision.cuda_device: 0 -> ошибка с vision.cuda_device, файлов нет.
	t.Run("hip ordinal mismatch refuses", func(t *testing.T) {
		rcPath := filepath.Join(t.TempDir(), "strata-hip0.json")
		writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, map[string]any{
			"backend":     "hip",
			"gpu":         0,
			"hip_ordinal": 1,
			"vision":      map[string]any{"gpu": true, "cuda_device": 0},
		}))
		runDir := filepath.Join(t.TempDir(), "run")
		_, err := Prepare(config.Model{ID: "m", Base: "m", RT: rt, Path: rcPath}, Host{Port: 18094, RunDir: runDir, LogDir: t.TempDir(), LogMaxMiB: 10})
		assertPrepareError(t, err, "prepare", "vision.cuda_device")
		assertNoFilesInDir(t, runDir)
	})

	// AC41: cuda_device: 1 -> подготовка успешна, производный конфиг записан.
	t.Run("hip ordinal match succeeds", func(t *testing.T) {
		rcPath := filepath.Join(t.TempDir(), "strata-hip1.json")
		writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, map[string]any{
			"backend":     "hip",
			"gpu":         0,
			"hip_ordinal": 1,
			"vision":      map[string]any{"gpu": true, "cuda_device": 1},
		}))
		runDir := filepath.Join(t.TempDir(), "run")
		l, err := Prepare(config.Model{ID: "m", Base: "m", RT: rt, Path: rcPath}, Host{Port: 18094, RunDir: runDir, LogDir: t.TempDir(), LogMaxMiB: 10})
		if err != nil {
			t.Fatalf("Prepare hip match: %v", err)
		}
		if _, err := os.Stat(l.Derived); err != nil {
			t.Fatalf("derived config not written: %v", err)
		}
	})
}

// U9 / §4.4: Prepare берёт программу, папку и default_args только из m.RT и Host.
func TestPrepareUsesOnlyRT(t *testing.T) {
	tmp := t.TempDir()
	dir1 := filepath.Join(tmp, "llama1")
	dir2 := filepath.Join(tmp, "llama2")
	exe1 := filepath.Join(dir1, "llama-server.exe")
	exe2 := filepath.Join(dir2, "custom-llama.exe")
	testutil.StubFile(t, exe1)
	testutil.StubFile(t, exe2)

	// На диске создаём конфиг с другим путём программы — Prepare его не читает.
	hd := testutil.NewHostDir(t, testutil.HostOptions{ServerExe: exe1})
	h := HostFrom(&config.Config{
		Path:    hd.Config,
		Llama:   config.Llama{ServerExe: exe1, Port: 18095, DefaultArgs: []string{"--from-cfg"}},
		Logging: config.Logging{Dir: filepath.Join(tmp, "logs"), MaxSizeMiB: 10},
	})
	if h.RunDir != filepath.Join(filepath.Dir(hd.Config), "run") {
		t.Fatalf("HostFrom RunDir = %q", h.RunDir)
	}

	rt2 := config.LlamaRuntimeSpec(exe2, []string{"--from-rt2"})
	m := config.Model{ID: "m", Base: "m", RT: rt2, Path: filepath.Join(tmp, "m.gguf"), Args: []string{"-c", "4096"}}
	got, err := Prepare(m, h)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got.Exe != exe2 || got.Dir != rt2.Dir {
		t.Fatalf("got exe=%q dir=%q, want exe=%q dir=%q", got.Exe, got.Dir, exe2, rt2.Dir)
	}
	wantArgs := []string{"--from-rt2", "-c", "4096", "-m", m.Path, "--host", "127.0.0.1", "--port", strconv.Itoa(h.Port)}
	if !reflect.DeepEqual(got.Args, wantArgs) {
		t.Fatalf("Args = %q, want %q", got.Args, wantArgs)
	}
}

// ПР10 §6.2: EngineLogPath различает регистр (A vs a), лежит внутри logging.dir и совпадает с путём, который пишет Prepare.
func TestEngineLogPath(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))

	logDir := filepath.Join(tmp, "logs")
	h := Host{Port: 18096, RunDir: filepath.Join(tmp, "run"), LogDir: logDir, LogMaxMiB: 10}
	pA := EngineLogPath(h, "A")
	pa := EngineLogPath(h, "a")
	if pA == pa {
		t.Fatalf("EngineLogPath must distinguish case: both %q", pA)
	}
	if filepath.Dir(pA) != filepath.Clean(logDir) || filepath.Dir(pa) != filepath.Clean(logDir) {
		t.Fatalf("EngineLogPath outside logging.dir: %q, %q", pA, pa)
	}
	if filepath.Base(pA) != "strata-m-41.engine.log" || filepath.Base(pa) != "strata-m-61.engine.log" {
		t.Fatalf("unexpected log names: %q, %q", pA, pa)
	}

	l, err := Prepare(config.Model{
		ID:   "A",
		Base: "A",
		RT:   config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true},
		Path: rcPath,
	}, h)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(l.Derived)
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d["log"] != pA {
		t.Fatalf("derived config log = %v, want %q", d["log"], pA)
	}
}
