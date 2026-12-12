//go:build darwin || linux

package kinds_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

func TestUnixDetect(t *testing.T) {
	dir := t.TempDir()
	stub(t, filepath.Join(dir, "terminal/current/python/python.exe"), "")
	stub(t, filepath.Join(dir, "terminal/current/serve/server.py"), "")
	stub(t, filepath.Join(dir, "llama-server.exe"), "")
	if ok, why := kinds.Check("strata", dir, "", canonical); ok || why != "Strata requires Windows" {
		t.Fatalf("strata: %v %q", ok, why)
	}
	path := filepath.Join(dir, "llama-server")
	stub(t, path, "")
	if p := kinds.Detect(dir, canonical); p.Available || p.Kind != "" {
		t.Fatalf("recognized a non-executable: %+v", p)
	}
	if ok, _ := kinds.Check("llama", dir, "", canonical); ok {
		t.Fatal("unexpected non-executable llama-server")
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if p := kinds.Detect(dir, canonical); !p.Available || p.Kind != "llama" {
		t.Fatalf("llama-server not recognized: %+v", p)
	}
	if err := os.Symlink(path, filepath.Join(dir, "custom")); err != nil {
		t.Fatal(err)
	}
	if ok, why := kinds.Check("llama", dir, "custom", canonical); !ok {
		t.Fatalf("symlink to a custom executable: %s", why)
	}
	if err := os.Mkdir(filepath.Join(dir, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(dir, "child"), link); err != nil {
		t.Fatal(err)
	}
	if ok, why := kinds.Check("llama", link+"/..", "", canonical); !ok {
		t.Fatalf("parent of symlink target: %s", why)
	}
}
