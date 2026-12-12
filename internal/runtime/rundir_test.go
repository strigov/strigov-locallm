//go:build windows

package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/hostfile"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// Q16: сообщения отказа подготовки уходят клиенту (GET /api/status failed[].message) — в них нет путей и текста
// системной ошибки; подробности остаются в Err для журнала хоста.
func TestQ16PrepareErrorsHaveNoPaths(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))

	noPath := func(t *testing.T, err error, extra ...string) {
		t.Helper()
		var re *Error
		if !errors.As(err, &re) {
			t.Fatalf("err = %v (%T), want *runtime.Error", err, err)
		}
		msg := strings.ToLower(re.Message)
		for _, s := range append([]string{tmp, filepath.ToSlash(tmp), filepath.Base(tmp)}, extra...) {
			if strings.Contains(msg, strings.ToLower(s)) {
				t.Fatalf("Message %q contains %q", re.Message, s)
			}
		}
		if re.Err == nil || !strings.Contains(strings.ToLower(re.Err.Error()), strings.ToLower(filepath.Base(tmp))) {
			t.Fatalf("Err = %v, want details with the path for the host log", re.Err)
		}
	}

	t.Run("engine log Stat fails", func(t *testing.T) {
		h := Host{Port: 18092, RunDir: filepath.Join(tmp, "run1"), LogDir: filepath.Join(tmp, "bad<logs"), LogMaxMiB: 1}
		_, err := Prepare(config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}, h)
		noPath(t, err, "bad<logs", "syntax")
	})

	t.Run("run file is a directory", func(t *testing.T) {
		runDir := filepath.Join(tmp, "run2")
		if err := os.MkdirAll(filepath.Join(runDir, RunKey("A"), "config.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		h := Host{Port: 18092, RunDir: runDir, LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 1}
		_, err := Prepare(config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}, h)
		noPath(t, err)
	})

	t.Run("source Stat fails", func(t *testing.T) {
		_, err := sourceFileInfos(config.Model{ID: "A", Path: filepath.Join(tmp, "missing.json")}, Host{})
		noPath(t, err, "missing.json")
	})

	t.Run("destination Stat fails", func(t *testing.T) {
		err := checkNotSameSource(filepath.Join(tmp, "bad<name", "config.json"), nil)
		noPath(t, err, "bad<name")
	})
}

// Q16: журнал движка .1 проверяется на совпадение с исходником только при фактической ротации.
func TestQ16EngineLogRotatedCheckedOnlyOnRotation(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))
	src, err := os.ReadFile(rcPath)
	if err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(tmp, "logs")
	h := Host{Port: 18092, RunDir: filepath.Join(tmp, "run"), LogDir: logDir, LogMaxMiB: 1}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	engineLog := EngineLogPath(h, "A")
	if err := os.Link(rcPath, engineLog+".1"); err != nil {
		t.Fatal(err)
	}
	m := config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}

	if _, err := Prepare(m, h); err != nil {
		t.Fatalf("Prepare without rotation: %v", err)
	}

	if err := os.WriteFile(engineLog, make([]byte, 1<<20+1), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Prepare(m, h)
	var re *Error
	if !errors.As(err, &re) || re.Message != config.MsgHostDirFile {
		t.Fatalf("Prepare with rotation onto the source: err = %v, want %q", err, config.MsgHostDirFile)
	}
	if got, err := os.ReadFile(rcPath); err != nil || string(got) != string(src) {
		t.Fatalf("source run config changed: err = %v", err)
	}
}

// Q13: hostfile.ExtendedPath не трогает уже расширенные и DOS-device пути.
func TestQ13ExtendedPath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`D:\run\a`, `\\?\D:\run\a`},
		{`\\server\share\run`, `\\?\UNC\server\share\run`},
		{`\\.\D:\run\a`, `\\.\D:\run\a`},
		{`\\?\D:\run\a`, `\\?\D:\run\a`},
		{`\\?\UNC\server\share\run`, `\\?\UNC\server\share\run`},
	} {
		if got := hostfile.ExtendedPath(tc.in); got != tc.want {
			t.Errorf("ExtendedPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
