//go:build darwin || linux

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func configureDesktop(s *sys) {
	s.dialog = func(text string) { fmt.Fprintln(s.stderr, text) }
	s.watchSignals = func(h *host) {
		ctx, stop := signal.NotifyContext(h.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			defer stop()
			<-ctx.Done()
			if h.ctx.Err() == nil {
				h.shutdown("signal")
			}
		}()
	}
	if runtime.GOOS != "darwin" {
		return
	}
	s.pickFolder = chooseFolder
	s.openURL = func(_ *slog.Logger, address string) error {
		u, err := url.Parse(address)
		if err != nil || u.Scheme != "http" || u.Host == "" || u.Path != "/ui/" {
			return fmt.Errorf("invalid panel address")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		// Do not forward diagnostics containing the one-time URL to the log.
		return exec.CommandContext(ctx, "/usr/bin/open", address).Run()
	}
	// The terminal owns the process. By default open the web UI once (--no-tray skips this).
	s.tray = func(h *host) error {
		if len(h.sched.Snapshot().Catalog) == 0 {
			h.openPanelAt("runtimes")
		} else {
			h.openPanel()
		}
		return nil
	}
}

// Data supplied by the panel is a separate argument, never AppleScript source.
func chooseFolder(ctx context.Context, start string) (string, error) {
	const script = `on run argv
		try
			if (count of argv) is 1 then
				set picked to choose folder default location (POSIX file (item 1 of argv) as alias)
			else
				set picked to choose folder
			end if
			return POSIX path of picked
		on error number -128
			return ""
		end try
	end run`
	args := []string{"-e", script}
	if filepath.IsAbs(start) {
		if stat, err := os.Stat(start); err == nil && stat.IsDir() {
			args = append(args, start)
		}
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", args...).Output()
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(string(out), "\n")
	if path == "" {
		return "", nil
	}
	return filepath.Clean(path), nil
}
