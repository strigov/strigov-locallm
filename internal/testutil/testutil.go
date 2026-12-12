// Package testutil — общие помощники тестов без GPU.
package testutil

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var (
	buildOnce sync.Once
	buildDir  string
	buildPath string
	buildErr  error
)

// Main запускает тесты пакета и удаляет каталог со сборкой fakeupstream.
func Main(m *testing.M) int {
	code := m.Run()
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
	return code
}

// BuildFakeUpstream собирает cmd/fakeupstream один раз на тестовый бинарь и возвращает путь к exe.
func BuildFakeUpstream(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		out, err := exec.Command("go", "env", "GOMOD").Output()
		if err != nil {
			buildErr = fmt.Errorf("go env GOMOD: %w", err)
			return
		}
		root := filepath.Dir(strings.TrimSpace(string(out)))
		if buildDir, buildErr = os.MkdirTemp("", "locallm-fakeupstream-"); buildErr != nil {
			return
		}
		buildPath = filepath.Join(buildDir, "fakeupstream.exe")
		cmd := exec.Command("go", "build", "-o", buildPath, "./cmd/fakeupstream")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build ./cmd/fakeupstream: %v\n%s", err, b)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return buildPath
}

const (
	freePortMin = 20000
	freePortMax = 40000
)

var (
	portsMu    sync.Mutex
	usedPorts  = map[int]bool{}
	portCursor = freePortMin + int((uint64(os.Getpid())*1103515245+uint64(time.Now().UnixNano()))%(freePortMax-freePortMin+1))
)

// FreePort — свободный порт на 127.0.0.1 вне динамического диапазона Windows (20000–40000) и без повторов в этом
// процессе (при исчерпании диапазона — запасной подбор через :0 без повторов).
func FreePort(t testing.TB) int {
	t.Helper()
	portsMu.Lock()
	defer portsMu.Unlock()

	span := freePortMax - freePortMin + 1
	for range span {
		p := portCursor
		portCursor++
		if portCursor > freePortMax {
			portCursor = freePortMin
		}
		if usedPorts[p] {
			continue
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		_ = ln.Close()
		usedPorts[p] = true
		return p
	}
	for range 256 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		if !usedPorts[p] {
			usedPorts[p] = true
			return p
		}
	}
	t.Fatal("FreePort: no unused free port found")
	return 0
}

// ProcessAlive — процесс с этим PID существует и ещё не завершился.
func ProcessAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev != windows.WAIT_OBJECT_0
}

// KillPID завершает процесс, если он жив (уборка сирот в t.Cleanup).
func KillPID(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
		_ = p.Release()
	}
}

// Taskkill — taskkill /f процесса p, пока тест удерживает его дескриптор (os.Process.WithHandle): PID не может
// достаться другому процессу на время вызова. Процесс уже ожидан (Wait) — ошибка, taskkill не вызывается.
func Taskkill(p *os.Process) ([]byte, error) {
	var out []byte
	var runErr error
	err := p.WithHandle(func(uintptr) {
		out, runErr = exec.Command("taskkill", "/f", "/pid", fmt.Sprint(p.Pid)).CombinedOutput()
	})
	if err != nil {
		return nil, fmt.Errorf("process %d handle: %w", p.Pid, err)
	}
	return out, runErr
}

// StubFile создаёт пустой файл (и каталоги к нему).
func StubFile(t testing.TB, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
