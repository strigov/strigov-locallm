//go:build windows

package kinds_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// fakeStrata — раскладка установки Strata: terminal\<версия>\{python\python.exe, serve\server.py, VERSION} и
// terminal\current — junction на папку версии.
func fakeStrata(t *testing.T, root, version string) string {
	t.Helper()
	ver := filepath.Join(root, "terminal", "0.1.75.2")
	stub(t, filepath.Join(ver, "python", "python.exe"), "")
	stub(t, filepath.Join(ver, "serve", "server.py"), "")
	stub(t, filepath.Join(ver, "VERSION"), version)
	junction(t, filepath.Join(root, "terminal", "current"), ver)
	return root
}

func noOutsidePath(t *testing.T, p kinds.Probe, outside ...string) {
	t.Helper()
	for _, o := range outside {
		if strings.Contains(strings.ToLower(p.Problem), strings.ToLower(o)) {
			t.Fatalf("problem %q names a path outside the folder (%s)", p.Problem, o)
		}
	}
}

// U1 §15.2: Detect — папка llama, папка Strata, пустая папка, файл вместо папки; junction current внутрь и наружу.
func TestU1Detect(t *testing.T) {
	t.Run("llama", func(t *testing.T) {
		dir := t.TempDir()
		stub(t, filepath.Join(dir, "llama-server.exe"), "")
		p := kinds.Detect(dir, canonical)
		want, _ := canonical(dir)
		if p.Kind != "llama" || p.Dir != want || p.Version != "" || !p.Available || p.Problem != "" {
			t.Fatalf("probe %+v, want llama in %s", p, want)
		}
		if ok, why := kinds.Check("llama", dir, "llama-server.exe", canonical); !ok || why != "" {
			t.Fatalf("Check llama = %v %q", ok, why)
		}
		if ok, why := kinds.Check("llama", dir, "other.exe", canonical); ok || why != `other.exe not found in the runtime folder` {
			t.Fatalf("Check llama other.exe = %v %q", ok, why)
		}
	})
	t.Run("strata", func(t *testing.T) {
		dir := fakeStrata(t, filepath.Join(t.TempDir(), "Strata-Q4"), "0.1.75.2\r\nbuilt 2026-12-01\r\n")
		p := kinds.Detect(dir, canonical)
		want, _ := canonical(dir)
		if p.Kind != "strata" || p.Dir != want || p.Version != "0.1.75.2" || !p.Available || p.Problem != "" {
			t.Fatalf("probe %+v, want strata 0.1.75.2 in %s", p, want)
		}
		if ok, why := kinds.Check("strata", dir, "", canonical); !ok || why != "" {
			t.Fatalf("Check strata = %v %q", ok, why)
		}
	})
	t.Run("strata before llama", func(t *testing.T) {
		dir := fakeStrata(t, filepath.Join(t.TempDir(), "both"), "0.1.75.0")
		stub(t, filepath.Join(dir, "llama-server.exe"), "")
		if p := kinds.Detect(dir, canonical); p.Kind != "strata" || p.Version != "0.1.75.0" {
			t.Fatalf("probe %+v, want strata first", p)
		}
	})
	t.Run("empty folder", func(t *testing.T) {
		dir := t.TempDir()
		p := kinds.Detect(dir, canonical)
		if p.Kind != "" || p.Available || p.Problem != "no llama-server.exe and no Strata terminal in the folder" {
			t.Fatalf("probe %+v", p)
		}
		if ok, why := kinds.Check("llama", dir, "llama-server.exe", canonical); ok || why != "llama-server.exe not found in the runtime folder" {
			t.Fatalf("Check llama = %v %q", ok, why)
		}
		if ok, why := kinds.Check("strata", dir, "", canonical); ok || why != `terminal\current\python\python.exe not found in the runtime folder` {
			t.Fatalf("Check strata = %v %q", ok, why)
		}
	})
	t.Run("missing folder", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "gone")
		p := kinds.Detect(dir, canonical)
		if p.Kind != "" || p.Available || p.Problem != "folder does not exist" {
			t.Fatalf("probe %+v", p)
		}
		if ok, why := kinds.Check("strata", dir, "", canonical); ok || why != "folder does not exist" {
			t.Fatalf("Check = %v %q", ok, why)
		}
	})
	t.Run("file instead of folder", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "llama-server.exe")
		stub(t, f, "")
		p := kinds.Detect(f, canonical)
		if p.Kind != "" || p.Available || p.Problem != "not a folder" {
			t.Fatalf("probe %+v", p)
		}
		if ok, why := kinds.Check("llama", f, "llama-server.exe", canonical); ok || why != "not a folder" {
			t.Fatalf("Check = %v %q", ok, why)
		}
	})
	t.Run("junction current inside", func(t *testing.T) {
		// junction внутри папки рантайма: terminal\current → terminal\0.1.75.2 (как у установок владельца)
		dir := fakeStrata(t, filepath.Join(t.TempDir(), "rt"), "0.1.75.2")
		if p := kinds.Detect(dir, canonical); p.Kind != "strata" || !p.Available {
			t.Fatalf("probe %+v", p)
		}
	})
	t.Run("junction current outside", func(t *testing.T) {
		base := t.TempDir()
		outside := filepath.Join(base, "elsewhere", "0.1.75.2")
		stub(t, filepath.Join(outside, "python", "python.exe"), "")
		stub(t, filepath.Join(outside, "serve", "server.py"), "")
		stub(t, filepath.Join(outside, "VERSION"), "0.1.75.2")
		dir := filepath.Join(base, "rt")
		if err := os.MkdirAll(filepath.Join(dir, "terminal"), 0o755); err != nil {
			t.Fatal(err)
		}
		junction(t, filepath.Join(dir, "terminal", "current"), outside)
		p := kinds.Detect(dir, canonical)
		if p.Kind != "" || p.Available || p.Version != "" || p.Problem != `terminal\current leads outside the runtime folder` {
			t.Fatalf("probe %+v", p)
		}
		noOutsidePath(t, p, outside, filepath.Join(base, "elsewhere"))
		if ok, why := kinds.Check("strata", dir, "", canonical); ok || why != `terminal\current leads outside the runtime folder` {
			t.Fatalf("Check = %v %q", ok, why)
		}
		// llama-server.exe в той же папке: папка — рантайм llama, Strata наружу не принимается
		stub(t, filepath.Join(dir, "llama-server.exe"), "")
		if p := kinds.Detect(dir, canonical); p.Kind != "llama" || p.Version != "" {
			t.Fatalf("probe %+v, want llama", p)
		}
	})
	t.Run("junction current outside with files back inside", func(t *testing.T) {
		// terminal\current ведёт наружу, а python и serve там — junction обратно в папку рантайма: рабочий каталог
		// запуска (terminal\current) всё равно снаружи
		base := t.TempDir()
		dir := filepath.Join(base, "rt")
		stub(t, filepath.Join(dir, "real", "python", "python.exe"), "")
		stub(t, filepath.Join(dir, "real", "serve", "server.py"), "")
		outside := filepath.Join(base, "elsewhere")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		junction(t, filepath.Join(outside, "python"), filepath.Join(dir, "real", "python"))
		junction(t, filepath.Join(outside, "serve"), filepath.Join(dir, "real", "serve"))
		if err := os.MkdirAll(filepath.Join(dir, "terminal"), 0o755); err != nil {
			t.Fatal(err)
		}
		junction(t, filepath.Join(dir, "terminal", "current"), outside)
		p := kinds.Detect(dir, canonical)
		if p.Kind != "" || p.Problem != `terminal\current leads outside the runtime folder` {
			t.Fatalf("probe %+v", p)
		}
		noOutsidePath(t, p, outside)
	})
	t.Run("llama check does not resolve the folder", func(t *testing.T) {
		// §5.2: доверенная UNC-папка llama проверяется по файлу, без разрешения через сеть
		dir := t.TempDir()
		stub(t, filepath.Join(dir, "llama-server.exe"), "")
		fail := func(string) (string, error) { return "", errors.New("network path cannot be resolved") }
		if ok, why := kinds.Check("llama", dir, "llama-server.exe", fail); !ok || why != "" {
			t.Fatalf("Check llama = %v %q", ok, why)
		}
		if ok, why := kinds.Check("llama", dir, "other.exe", fail); ok || why != "other.exe not found in the runtime folder" {
			t.Fatalf("Check llama other.exe = %v %q", ok, why)
		}
	})
	t.Run("version longer than 64 bytes", func(t *testing.T) {
		dir := fakeStrata(t, filepath.Join(t.TempDir(), "rt"), strings.Repeat("9", 65)+"\n")
		if p := kinds.Detect(dir, canonical); p.Kind != "strata" || p.Version != "" || !p.Available {
			t.Fatalf("probe %+v", p)
		}
		dir = fakeStrata(t, filepath.Join(t.TempDir(), "rt"), strings.Repeat("9", 64)+"\n")
		if p := kinds.Detect(dir, canonical); p.Version != strings.Repeat("9", 64) {
			t.Fatalf("64-byte version not shown: %+v", p)
		}
	})
	t.Run("version with unprintable characters", func(t *testing.T) {
		for _, v := range []string{"0.1\x0175", "0.1.75\x1b[31m", "\xff\xfe0.1", "\t0.1.75\t", strings.Repeat("9", 64) + "  \r\n"} {
			dir := fakeStrata(t, filepath.Join(t.TempDir(), "rt"), v)
			if p := kinds.Detect(dir, canonical); p.Kind != "strata" || p.Version != "" {
				t.Fatalf("version %q: probe %+v", v, p)
			}
		}
	})
}
