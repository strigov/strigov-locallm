//go:build windows

package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// fakeLlamaDir — папка с fakeupstream.exe под именем llama-server.exe; файл записи запусков в окружении теста.
func fakeLlamaDir(t *testing.T) (dir, rec string) {
	t.Helper()
	data, err := os.ReadFile(testutil.BuildFakeUpstream(t))
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(t.TempDir(), "llama")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server.exe"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	rec = filepath.Join(t.TempDir(), "record.jsonl")
	t.Setenv("LOCALLM_FAKE_RECORD", rec)
	return dir, rec
}

type launch struct {
	Exe, Cwd string
	Args     []string
}

func launches(t *testing.T, rec string) []launch {
	t.Helper()
	data, err := os.ReadFile(rec)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []launch
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r launch
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// ПР11, D8: модель недоступного рантайма — LoadError{runtime_unavailable} без процесса; текст зависит от того,
// вернулась ли программа.
func TestSpawnRefusesUnavailableRuntime(t *testing.T) {
	s, m := newTestSupervisor(t)
	dir, rec := fakeLlamaDir(t)
	m.RT = config.LlamaRuntimeSpec(filepath.Join(dir, "llama-server.exe"), nil)
	m.RT.ID, m.RT.Available, m.RT.Problem = "L", false, "folder does not exist"
	_, err := s.Start(context.Background(), m)
	var le *LoadError
	want := `runtime "L" was not available when the models were applied; apply the models file again`
	if !errors.As(err, &le) || le.Reason != "runtime_unavailable" || le.ExitCode != -1 || le.Error() != want ||
		len(le.Tail) != 1 || le.Tail[0] != want {
		t.Fatalf("program is back: %#v", err)
	}
	m.RT.Dir, m.RT.Argv0 = filepath.Join(dir, "gone"), filepath.Join(dir, "gone", "llama-server.exe")
	_, err = s.Start(context.Background(), m)
	if want := `runtime "L" is not available: folder does not exist`; !errors.As(err, &le) || le.Reason != "runtime_unavailable" || le.Error() != want {
		t.Fatalf("program is missing: %#v", err)
	}
	if s.Status().Running || launches(t, rec) != nil || s.gen != 0 {
		t.Fatal("a process was created")
	}
	t.Run("explicit available RT starts", func(t *testing.T) {
		s, m := newTestSupervisor(t, "--fail-load")
		dir, rec := fakeLlamaDir(t)
		m.RT = config.LlamaRuntimeSpec(filepath.Join(dir, "llama-server.exe"), nil)
		if _, err := s.Start(context.Background(), m); !errors.As(err, &le) || le.Reason != "exited" {
			t.Fatalf("err %v", err)
		}
		got := launches(t, rec)
		if len(got) != 1 || got[0].Exe != filepath.Join(dir, "llama-server.exe") || got[0].Cwd != m.RT.Dir ||
			got[0].Args[0] != "--fail-load" {
			t.Fatalf("launches %+v", got)
		}
	})
}
