//go:build windows

package logging

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/hostfile"
)

var hostfileInfo = hostfile.Info

// F12 П1: файл журнала хоста с двумя именами (жёсткая ссылка на чужой файл) не дописывается, не ротируется и не
// удаляется: он уходит в .user-<UTC>.bak, хост пишет в свежий файл, другое имя цело байт в байт.
func TestF12LinkedLogFilesUntouched(t *testing.T) {
	want := []byte(`[[1,false],[2,-1.5]]`)
	link := func(t *testing.T, dst string) string {
		t.Helper()
		src := filepath.Join(t.TempDir(), "src.json")
		if err := os.WriteFile(src, want, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(src, dst); err != nil {
			t.Fatal(err)
		}
		return src
	}
	intact := func(t *testing.T, src string) {
		t.Helper()
		if got, err := os.ReadFile(src); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("source changed: %v %q", err, got)
		}
	}
	baks := func(t *testing.T, dir string) int {
		t.Helper()
		m, _ := filepath.Glob(filepath.Join(dir, "*.user-*.bak"))
		return len(m)
	}

	t.Run("host.log open", func(t *testing.T) {
		dir := t.TempDir()
		src := link(t, filepath.Join(dir, "host.log"))
		log, c, err := Open(dir, "info", 10, 5, false)
		if err != nil {
			t.Fatal(err)
		}
		log.Info("hello")
		c.Close()
		intact(t, src)
		b, _ := os.ReadFile(filepath.Join(dir, "host.log"))
		if !strings.Contains(string(b), "hello") || !strings.Contains(string(b), ".bak") || baks(t, dir) != 1 {
			t.Fatalf("host.log %q, baks %d", b, baks(t, dir))
		}
	})

	t.Run("rotation reopen and discard", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "host.log")
		r, err := NewRotatingFile(p, 10, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := r.Write([]byte("0123456789")); err != nil {
			t.Fatal(err)
		}
		// самое старое поколение host.1.log — жёсткая ссылка: при ротации оно не удаляется
		src1 := link(t, filepath.Join(dir, "host.1.log"))
		if _, err := r.Write([]byte("abcdefghij")); err != nil { // host.log → host.1.log, старый host.1.log — в discard
			t.Fatal(err)
		}
		intact(t, src1)
		if baks(t, dir) != 1 {
			t.Fatalf("discarded linked generation not preserved: %d", baks(t, dir))
		}
	})

	// Q24: max_files=3 — промежуточное поколение host.1.log и самое старое host.2.log — жёсткие ссылки: при ротации
	// ни одно не сдвигается и не удаляется под своим содержимым, оба уходят в .bak, исходники целы.
	t.Run("rotation intermediate generations", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "host.log")
		r, err := NewRotatingFile(p, 10, 3)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := r.Write([]byte("0123456789")); err != nil {
			t.Fatal(err)
		}
		src1 := link(t, filepath.Join(dir, "host.1.log"))
		src2 := link(t, filepath.Join(dir, "host.2.log"))
		if _, err := r.Write([]byte("abcdefghij")); err != nil {
			t.Fatal(err)
		}
		intact(t, src1)
		intact(t, src2)
		for _, g := range []string{"host.1.log", "host.2.log"} {
			if m, _ := filepath.Glob(filepath.Join(dir, g+".user-*.bak")); len(m) != 1 {
				t.Fatalf("%s not preserved: %v", g, m)
			}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "host.1.log")); err != nil || string(b) != "0123456789" {
			t.Fatalf("host.1.log %q %v", b, err)
		}
		for _, g := range []string{"host.1.log", "host.2.log"} {
			if n, _, _ := hostfileInfo(filepath.Join(dir, g)); n > 1 {
				t.Fatalf("%s still has %d names", g, n)
			}
		}
	})

	// R8: точка повторной обработки под именем host.log (junction; символьная ссылка на файл, если доступна) —
	// уходит в .bak, хост пишет в свежий файл, цель ссылки цела.
	t.Run("reparse point as host.log", func(t *testing.T) {
		for _, kind := range []string{"junction", "symlink"} {
			t.Run(kind, func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(t.TempDir(), "target")
				p := filepath.Join(dir, "host.log")
				if kind == "junction" {
					if err := os.MkdirAll(target, 0o755); err != nil {
						t.Fatal(err)
					}
					if out, err := exec.Command("cmd", "/c", "mklink", "/J", p, target).CombinedOutput(); err != nil {
						t.Fatalf("mklink /J: %v\n%s", err, out)
					}
				} else {
					if err := os.WriteFile(target, want, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, p); err != nil {
						t.Skipf("symlinks are not available: %v", err)
					}
				}
				log, c, err := Open(dir, "info", 10, 5, false)
				if err != nil {
					t.Fatal(err)
				}
				log.Info("hello")
				c.Close()
				if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
					t.Fatalf("host.log is not a fresh file: %v", err)
				}
				if kind == "symlink" {
					intact(t, target)
				}
				if baks(t, dir) != 1 {
					t.Fatalf("baks %d", baks(t, dir))
				}
			})
		}
	})

	t.Run("crash.log", func(t *testing.T) {
		dir := t.TempDir()
		src := link(t, filepath.Join(dir, "crash.log"))
		f, preserved, err := OpenCrashFile(dir, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("panic\n")
		f.Close()
		intact(t, src)
		if len(preserved) != 1 {
			t.Fatalf("preserved %v", preserved)
		}
		// crash.1.log — ссылка, crash.log большой: перенос crash.log → crash.1.log не заменяет ссылку
		src1 := link(t, filepath.Join(dir, "crash.1.log"))
		if err := os.WriteFile(filepath.Join(dir, "crash.log"), bytes.Repeat([]byte("a"), 101), 0o644); err != nil {
			t.Fatal(err)
		}
		f, preserved, err = OpenCrashFile(dir, 100)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		intact(t, src1)
		if len(preserved) != 1 {
			t.Fatalf("preserved %v", preserved)
		}
	})
}
