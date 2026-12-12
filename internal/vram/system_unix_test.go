//go:build darwin || linux

package vram

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestUnixProbe(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, source := range []string{"", "auto", "none"} {
		log, buf := captureLog()
		probe, err := Detect(context.Background(), source, log)
		if err != nil || probe.Name() != "none" {
			t.Fatalf("Detect(%q): %v, %v", source, probe, err)
		}
		if runtime.GOOS == "darwin" && strings.Contains(buf.String(), "skipped") {
			t.Fatalf("unexpected probe on macOS: %s", buf)
		}
	}
	if _, err := Detect(context.Background(), "pdh", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pdh: %v", err)
	}
	if runtime.GOOS == "darwin" {
		if _, err := Detect(context.Background(), "nvidia-smi", nil); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("nvidia-smi: %v", err)
		}
	}
}
