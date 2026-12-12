//go:build darwin || linux

package hostfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnMovesSymlinkItself(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "host.log")
	for _, dangling := range []bool{true, false} {
		if !dangling {
			if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		bak, err := Own(path)
		if err != nil {
			t.Fatal(err)
		}
		if dst, err := os.Readlink(bak); err != nil || dst != target {
			t.Fatalf("backup points at %q: %v", dst, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("original link remains: %v", err)
		}
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "original" {
		t.Fatalf("target changed: %q %v", got, err)
	}
	if _, err := Own(dir); err == nil {
		t.Fatal("directory cannot be treated as a log file")
	}
}

func TestMoveNoReplace(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	for _, p := range []string{from, to} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := moveFileNoReplace(from, to); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected EEXIST: %v", err)
	}
	for _, p := range []string{from, to} {
		if data, err := os.ReadFile(p); err != nil || string(data) != p {
			t.Fatalf("%q changed: %q %v", p, data, err)
		}
	}
}
