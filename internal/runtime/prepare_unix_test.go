//go:build darwin || linux

package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
)

func TestPrepareLlamaUnix(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "llama runtime")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Символическая ссылка в bin, как при установке через Homebrew.
	server := filepath.Join(root, "fake-server")
	if err := os.WriteFile(server, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "llama-server")
	if err := os.Symlink(server, exe); err != nil {
		t.Fatal(err)
	}
	m := config.Model{
		ID: "tiny", Path: filepath.Join(root, "weights 1.gguf"),
		RT: config.LlamaRuntimeSpec(exe, []string{"-ngl", "99"}), Args: []string{"-c", "2048"},
	}
	h := Host{Port: 18081, Environ: []string{"LLAMA_API_KEY=secret", "LLAMA_ARG_HOST=wrong", "LANG=C"}}
	launch, err := Prepare(m, h)
	if err != nil {
		t.Fatal(err)
	}
	if launch.Exe != exe || launch.Dir != m.RT.Dir || !slices.Equal(launch.Env, []string{"LANG=C"}) {
		t.Fatalf("launch: %+v", launch)
	}
	cmd := exec.Command(launch.Exe, launch.Args...)
	cmd.Dir, cmd.Env = launch.Dir, launch.Env
	out, err := cmd.Output()
	want := []string{"-ngl", "99", "-c", "2048", "-m", m.Path, "--host", "127.0.0.1", "--port", "18081"}
	if err != nil || string(out) != strings.Join(want, "\n")+"\n" {
		t.Fatalf("args: %q, %v", out, err)
	}
	if err := os.Chmod(server, 0o600); err != nil {
		t.Fatal(err)
	}
	var refusal *Error
	if _, err := Prepare(m, h); !errors.As(err, &refusal) || refusal.Reason != "runtime_unavailable" {
		t.Fatalf("non-executable: %v", err)
	}
	m.RT.Kind = config.KindStrata
	if _, err := Prepare(m, h); !errors.As(err, &refusal) || refusal.Reason != "runtime_unavailable" {
		t.Fatalf("strata: %v", err)
	}
}
