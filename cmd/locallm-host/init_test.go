package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
)

func TestInitialConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	name := config.DefaultConfigPath()
	if err := createInitialConfig(name); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models) != 0 || cfg.Server.Listen != "127.0.0.1:8080" {
		t.Fatal("unsafe or non-empty initial config")
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(name)
		if err != nil || st.Mode().Perm()&0077 != 0 {
			t.Fatal("config permissions")
		}
	}
	const changed = "server:\n  listen: 127.0.0.1:9222\n"
	if err := os.WriteFile(name, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if err := createInitialConfig(name); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(name); err != nil || string(b) != changed {
		t.Fatal("replaced an existing configuration")
	}
	if createInitialConfig("locallm.yaml") == nil {
		t.Fatal("created relative configuration")
	}
}
