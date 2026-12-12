//go:build darwin || linux

package gguf

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestUnixRejectsSpecialFiles(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "secret.gguf")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{pipe, "/dev/null", pipe + "-absent"} {
		done := make(chan error, 1)
		go func() {
			_, err := ReadInfo(context.Background(), p)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || strings.Contains(err.Error(), p) {
				t.Fatalf("expected path-free error for %s, got %v", p, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("blocked on %s", p)
		}
	}
}
