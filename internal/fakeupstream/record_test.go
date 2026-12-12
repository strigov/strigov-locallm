package fakeupstream

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.Main(m)) }

// П. 14 F2: собранный fakeupstream.exe под именем llama-server.exe с LOCALLM_FAKE_RECORD дописывает одну строку JSON
// {"exe", "cwd", "args"} на запуск; без переменной — ничего.
func TestLlamaModeRecord(t *testing.T) {
	src := testutil.BuildFakeUpstream(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "llama-server.exe")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, data, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "record.jsonl")
	args := []string{"--fail-load", "-m", `C:\m\x.gguf`, "--port", "1"}
	run := func(record bool) {
		cmd := exec.Command(exe, args...)
		cmd.Dir = dir
		cmd.Env = os.Environ()
		if record {
			cmd.Env = append(cmd.Env, "LOCALLM_FAKE_RECORD="+rec)
		}
		if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("exit %v", err)
		}
	}
	run(false)
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Fatalf("record written without the variable: %v", err)
	}
	run(true)
	run(true)
	lines := strings.Split(strings.TrimSuffix(readFile(t, rec), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	for _, l := range lines {
		var r struct {
			Exe, Cwd string
			Args     []string
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r.Exe != exe || r.Cwd != dir || !reflect.DeepEqual(r.Args, args) {
			t.Fatalf("record %+v, want exe %s cwd %s", r, exe, dir)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
