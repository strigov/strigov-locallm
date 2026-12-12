//go:build darwin || linux

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
)

// Тот же бинарник играет роль сервера и его дочернего процесса. Супервизор идёт
// обычным путём через Prepare, exec, оба пайпа, /health и Stop.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--test-child":
			time.Sleep(20 * time.Second)
			os.Exit(2)
		case "--test-server":
			os.Exit(runTestServer(os.Args[2:]))
		}
	}
	os.Exit(m.Run())
}

func runTestServer(args []string) int {
	if len(args) != 7 || !slices.Equal(args[1:6], []string{"-m", "model with spaces.gguf", "--host", "127.0.0.1", "--port"}) {
		fmt.Fprintln(os.Stderr, "unexpected args", args)
		return 1
	}
	fmt.Println("server stdout")
	fmt.Fprintln(os.Stderr, "server stderr")
	var child *exec.Cmd
	switch args[0] {
	case "exit":
		return 17
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
	case "group":
		// Дожидаемся выхода потомка. Если SIGTERM послан только ведущему,
		// успешного завершения и кода 0 не будет.
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		child = exec.Command(os.Args[0], "--test-child")
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		go func() {
			<-term
			_ = child.Wait()
			if status := child.ProcessState.Sys().(syscall.WaitStatus); status.Signal() == syscall.SIGTERM {
				os.Exit(0)
			}
			os.Exit(1)
		}()
	}
	var probes atomic.Int32
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if probes.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	if err := http.ListenAndServe(net.JoinHostPort(args[4], args[6]), nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return 1
}

func unixSupervisor(t *testing.T, mode string) (*Supervisor, config.Model) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	s := New(&config.Config{Llama: config.Llama{Port: port, StopTimeout: 3 * time.Second, LogLines: 100}}, nil)
	s.pollInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		if err := s.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s, config.Model{ID: "test", Path: "model with spaces.gguf", RT: config.LlamaRuntimeSpec(exe, nil), Args: []string{"--test-server", mode}}
}

func TestUnixProcessGroup(t *testing.T) {
	if err := EnterJob(); err != nil {
		t.Fatal(err)
	}
	s, m := unixSupervisor(t, "group")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	up, err := s.Start(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if gid, err := syscall.Getpgid(up.PID); err != nil || gid != up.PID || gid == syscall.Getpgrp() {
		t.Fatalf("pid=%d pgid=%d err=%v", up.PID, gid, err)
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if info := <-up.Done; info.Code != 0 || s.Status().Running {
		t.Fatalf("group did not stop cleanly: %+v", info)
	}
	if err := syscall.Kill(-up.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group %d still exists: %v", up.PID, err)
	}
	_, kind, logs, ok := s.LogsOf("", 100)
	if !ok || kind != config.KindLlama || !slices.Contains(logs, "server stdout") || !slices.Contains(logs, "server stderr") ||
		!strings.Contains(logs[0], "pid="+strconv.Itoa(up.PID)) {
		t.Fatalf("logs: %v", logs)
	}
}

func TestUnixForcedStop(t *testing.T) {
	s, m := unixSupervisor(t, "ignore")
	s.stopTimeout = 400 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	up, err := s.Start(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if info := <-up.Done; info.Code != -1 || s.Status().Running {
		t.Fatalf("expected forced stop: %+v", info)
	}
}

func TestUnixEarlyExit(t *testing.T) {
	s, m := unixSupervisor(t, "exit")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := s.Start(ctx, m)
	var le *LoadError
	if !errors.As(err, &le) || le.Reason != "exited" || le.ExitCode != 17 || !slices.Contains(le.Tail, "server stderr") || s.Status().Running {
		t.Fatalf("early exit: %#v", err)
	}
}
