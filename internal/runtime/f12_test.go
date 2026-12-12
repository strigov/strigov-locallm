//go:build windows

package runtime

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

const msgHostDirFile = "file cannot be inside a host service directory"

// wantHostDirRefusal — отказ подготовки с фиксированным текстом общего правила §6.2 (без путей).
func wantHostDirRefusal(t *testing.T, err error) {
	t.Helper()
	var re *Error
	if !errors.As(err, &re) || re.Reason != "prepare" || re.Message != msgHostDirFile || config.MsgHostDirFile != msgHostDirFile {
		t.Fatalf("err = %v, want prepare: %q (config.MsgHostDirFile = %q)", err, msgHostDirFile, config.MsgHostDirFile)
	}
}

func writeBytes(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sameBytes(t *testing.T, p string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s changed: err=%v got=%q want=%q", filepath.Base(p), err, got, want)
	}
}

// F12 (общее правило §6.2, I1): исходные файлы модели любого вида — run-конфиг Strata и файлы списков смещений
// вариантов llama и Strata — не могут лежать в каталоге run и в папке журналов; Prepare отказывает, ничего не пишет.
func TestF12SourcesOutsideHostDirs(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run")
	logDir := filepath.Join(tmp, "logs")
	for _, d := range []string{runDir, logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := Host{Port: 18094, RunDir: runDir, LogDir: logDir, LogMaxMiB: 10}

	strataDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, strataDir)
	canonRT, _ := config.Canonical(strataDir)
	srt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	goodRC := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, goodRC, baseRunConfig([]string{"--max-context", "65536"}, nil))

	llamaDir := filepath.Join(tmp, "llama")
	testutil.StubFile(t, filepath.Join(llamaDir, "llama-server.exe"))
	lrt := config.LlamaRuntimeSpec(filepath.Join(llamaDir, "llama-server.exe"), nil)
	lrt.ID, lrt.Available = "l", true
	gguf := filepath.Join(tmp, "m.gguf")
	testutil.StubFile(t, gguf)

	bias := []byte(`[[1,false]]`)
	rcInLogs := filepath.Join(logDir, "m.json")
	writeRunConfigObj(t, rcInLogs, baseRunConfig([]string{"--max-context", "65536"}, nil))
	rcInLogsBytes, _ := os.ReadFile(rcInLogs)

	for _, tc := range []struct {
		name string
		file string // исходный файл внутри служебной папки
		m    func(file string) config.Model
	}{
		{"llama bias in run", filepath.Join(runDir, "m-41", "config.json"), func(f string) config.Model {
			return config.Model{ID: "L", Base: "L", RT: lrt, Path: gguf, BiasFiles: []string{f}}
		}},
		{"llama bias in logs", filepath.Join(logDir, "llama-bias.json"), func(f string) config.Model {
			return config.Model{ID: "L", Base: "L", RT: lrt, Path: gguf, BiasFiles: []string{f}}
		}},
		{"strata bias in run", filepath.Join(runDir, "m-42", "name.txt"), func(f string) config.Model {
			return config.Model{ID: "A", Base: "A", RT: srt, Path: goodRC, BiasFiles: []string{f}}
		}},
		{"strata bias in logs", filepath.Join(logDir, "strata-m-41.engine.log.1"), func(f string) config.Model {
			return config.Model{ID: "A", Base: "A", RT: srt, Path: goodRC, BiasFiles: []string{f}}
		}},
		{"strata run config in logs", rcInLogs, func(f string) config.Model {
			return config.Model{ID: "A", Base: "A", RT: srt, Path: f}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := bias
			if tc.file == rcInLogs {
				want = rcInLogsBytes
			} else {
				writeBytes(t, tc.file, bias)
			}
			before := snapshotTree(t, runDir)
			logsBefore := snapshotTree(t, logDir)
			_, err := Prepare(tc.m(tc.file), h)
			wantHostDirRefusal(t, err)
			sameBytes(t, tc.file, want)
			if after := snapshotTree(t, runDir); len(after) != len(before) {
				t.Fatalf("run changed: before %v after %v", before, after)
			}
			if after := snapshotTree(t, logDir); len(after) != len(logsBefore) {
				t.Fatalf("logs changed: before %v after %v", logsBefore, after)
			}
		})
	}
}

// F12 (Q8): каталог планировщика держит только пути файлов списков (BiasFiles, без Variants); файл списка, жёстко
// связанный с архивом журнала движка, не заменяется журналом при ротации — Prepare отказывает, файл цел байт в байт.
func TestF12RotationKeepsVariantSource(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))
	logDir := filepath.Join(tmp, "logs")
	h := Host{Port: 18095, RunDir: filepath.Join(tmp, "run"), LogDir: logDir, LogMaxMiB: 1}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	biasPath := filepath.Join(tmp, "lists", "ru.json")
	bias := []byte(`[[1,false],[2,-1.5]]`)
	writeBytes(t, biasPath, bias)
	engineLog := EngineLogPath(h, "A")
	if err := os.Link(biasPath, engineLog+".1"); err != nil {
		t.Fatal(err)
	}
	logBytes := bytes.Repeat([]byte("x"), 1<<20+1)
	writeBytes(t, engineLog, logBytes)

	// Модель так, как её видит автомат: Variants отброшены, пути файлов списков сохранены.
	m := config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath, BiasFiles: []string{biasPath}}
	_, err := Prepare(m, h)
	wantHostDirRefusal(t, err)
	sameBytes(t, biasPath, bias)
	sameBytes(t, engineLog, logBytes)
	if fi, err := os.Stat(engineLog + ".1"); err != nil || fi.Size() != int64(len(bias)) {
		t.Fatalf("engine log archive replaced: err=%v", err)
	}
}

// F12 (Q11): locallm-host.json больше предела маркера читается как чужой файл — сохраняется в .bak, а не читается
// целиком; маркер хоста записан заново.
func TestF12HostMarkerSizeLimit(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))
	h := Host{Port: 18096, RunDir: filepath.Join(tmp, "run"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 10}
	m := config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}
	if _, err := Prepare(m, h); err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	marker := filepath.Join(h.RunDir, RunKey("A"), hostFilesName)
	if maxHostFilesSize != 64<<10 {
		t.Fatalf("maxHostFilesSize = %d, want %d", maxHostFilesSize, 64<<10)
	}
	valid, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	// Действительный JSON маркера, дополненный пробелами сверх предела: без ограничения он читался бы как свой.
	big := append(bytes.Clone(valid), bytes.Repeat([]byte(" "), maxHostFilesSize)...)
	if hf, ok := readHostFiles(marker); hf == nil || !ok {
		t.Fatalf("valid marker not read: %v %v", hf, ok)
	}
	writeBytes(t, marker, big)
	if hf, ok := readHostFiles(marker); hf != nil || ok {
		t.Fatalf("oversized marker read as host's: %v %v", hf, ok)
	}
	atLimit := append(bytes.Clone(valid), bytes.Repeat([]byte(" "), maxHostFilesSize-len(valid))...)
	writeBytes(t, marker, atLimit)
	if hf, ok := readHostFiles(marker); hf == nil || !ok {
		t.Fatalf("marker of exactly %d bytes not read: %v %v", maxHostFilesSize, hf, ok)
	}
	writeBytes(t, marker, big)
	if _, err := Prepare(m, h); err != nil {
		t.Fatalf("Prepare with oversized marker: %v", err)
	}
	baks, _ := filepath.Glob(marker + ".user-*.bak")
	if len(baks) != 1 {
		t.Fatalf("backups %v, want 1", baks)
	}
	sameBytes(t, baks[0], big)
	if hf, ok := readHostFiles(marker); hf == nil || !ok || strings.TrimSpace(hf.Name) == "" {
		t.Fatalf("host marker not rewritten: %v %v", hf, ok)
	}
}

// F12 (Q17): жёсткая ссылка исходника ДРУГОЙ модели каталога (файл списка смещений или run-конфиг Strata) под
// именем журнала движка модели B (strata-<ключ>.engine.log или .1) — Prepare(B) отказывает (Host.Sources — исходники
// всего каталога), исходник цел байт в байт; без ссылки та же подготовка проходит.
func TestF12CatalogSourceAtEngineLog(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcB := filepath.Join(tmp, "b.json")
	writeRunConfigObj(t, rcB, baseRunConfig([]string{"--max-context", "65536"}, nil))
	rcA := filepath.Join(tmp, "a.json")
	writeRunConfigObj(t, rcA, baseRunConfig([]string{"--max-context", "8192"}, nil))
	rcABytes, _ := os.ReadFile(rcA)
	biasA := filepath.Join(tmp, "lists", "a.json")
	bias := []byte(`[[1,false],[2,-1.5]]`)
	writeBytes(t, biasA, bias)
	logDir := filepath.Join(tmp, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gguf := filepath.Join(tmp, "l.gguf")
	testutil.StubFile(t, gguf)
	catalog := []config.Model{
		{ID: "A", Base: "A", RT: rt, Path: rcA, BiasFiles: []string{biasA}},
		{ID: "L", Base: "L", RT: config.RuntimeSpec{ID: "l", Kind: kinds.KindLlama}, Path: gguf, BiasFiles: []string{biasA}},
		{ID: "B", Base: "B", RT: rt, Path: rcB},
	}
	if got := CatalogSources(catalog); strings.Join(got, "|") != strings.Join([]string{rcA, biasA, rcB}, "|") {
		t.Fatalf("CatalogSources = %v, want [a.json lists\\a.json b.json] (без .gguf)", got)
	}
	h := Host{Port: 18096, RunDir: filepath.Join(tmp, "run"), LogDir: logDir, LogMaxMiB: 1, Sources: CatalogSources(catalog)}
	engineLog := EngineLogPath(h, "B")
	b := catalog[2]
	for _, tc := range []struct {
		name, src, at string
		want          []byte
		big           bool
	}{
		{"bias of A at engine log of B", biasA, engineLog, bias, false},
		{"run config of A at engine log of B", rcA, engineLog, rcABytes, false},
		{"bias of A at engine log archive of B", biasA, engineLog + ".1", bias, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.big {
				writeBytes(t, engineLog, bytes.Repeat([]byte("x"), 1<<20+1))
			}
			if err := os.Link(tc.src, tc.at); err != nil {
				t.Fatal(err)
			}
			_, err := Prepare(b, h)
			wantHostDirRefusal(t, err)
			sameBytes(t, tc.src, tc.want)
			for _, p := range []string{tc.at, engineLog, engineLog + ".1"} {
				if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			if _, err := Prepare(b, h); err != nil {
				t.Fatalf("Prepare without the link: %v", err)
			}
			sameBytes(t, tc.src, tc.want)
		})
	}
}

// F12 П1: файл в служебных папках с несколькими именами (жёсткая ссылка на файл, который НЕ исходник каталога, —
// сверка по SameFile его не видит) не дописывается, не ротируется, не заменяется и не удаляется: Prepare уводит его
// имя в .user-<UTC>.bak (Launch.Preserved) и продолжает со свежим файлом; другое имя цело байт в байт.
func TestF12LinkedHostFilesPreserved(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))
	logDir := filepath.Join(tmp, "logs")
	h := Host{Port: 18097, RunDir: filepath.Join(tmp, "run"), LogDir: logDir, LogMaxMiB: 1}
	m := config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}
	if _, err := Prepare(m, h); err != nil { // свои файлы в run
		t.Fatalf("first Prepare: %v", err)
	}
	engineLog := EngineLogPath(h, "A")
	sub := filepath.Join(h.RunDir, RunKey("A"))
	ext := []byte("user file\n")
	for _, tc := range []struct {
		name, at string
		big      bool // журнал движка больше предела: ротация в .1
		data     []byte
	}{
		{"engine log", engineLog, false, ext},
		{"engine log archive", engineLog + ".1", true, ext},
		{"name.txt", filepath.Join(sub, "name.txt"), false, []byte("A")},
		{"config.shared-settings.json", filepath.Join(sub, "config.shared-settings.json"), false, ext},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(tmp, "ext", strings.ReplaceAll(tc.name, " ", "-"))
			writeBytes(t, src, tc.data)
			if tc.big {
				writeBytes(t, engineLog, bytes.Repeat([]byte("x"), 1<<20+1))
			}
			if err := os.Remove(tc.at); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Link(src, tc.at); err != nil {
				t.Fatal(err)
			}
			l, err := Prepare(m, h)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			sameBytes(t, src, tc.data)
			if fi, err := os.Stat(tc.at); err == nil {
				sfi, _ := os.Stat(src)
				if os.SameFile(fi, sfi) {
					t.Fatalf("%s is still the user file", tc.name)
				}
			}
			found := false
			for _, b := range l.Preserved {
				found = found || strings.HasPrefix(b, tc.at+".user-")
			}
			if !found {
				t.Fatalf("preserved %v, want %s.user-*.bak", l.Preserved, tc.at)
			}
			sameBytes(t, src, tc.data)
		})
	}
}

// Q24 (Sol), R8, §6.2: точка повторной обработки под именем файла подкаталога run\<ключ>\ (символьная ссылка на файл)
// или журнала движка (символьная ссылка, junction) не останавливает запуск: Prepare уводит её имя в .user-<UTC>.bak
// (Launch.Preserved) и пишет свежий файл; цель ссылки цела байт в байт.
func TestF12ReparseHostFilesPreserved(t *testing.T) {
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "Strata")
	testutil.FakeStrata(t, rtDir)
	canonRT, _ := config.Canonical(rtDir)
	rt := config.RuntimeSpec{ID: "s", Kind: kinds.KindStrata, Dir: canonRT, Available: true}
	rcPath := filepath.Join(tmp, "strata-m.json")
	writeRunConfigObj(t, rcPath, baseRunConfig([]string{"--max-context", "65536"}, nil))
	h := Host{Port: 18098, RunDir: filepath.Join(tmp, "run"), LogDir: filepath.Join(tmp, "logs"), LogMaxMiB: 1}
	m := config.Model{ID: "A", Base: "A", RT: rt, Path: rcPath}
	if _, err := Prepare(m, h); err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	engineLog := EngineLogPath(h, "A")
	sub := filepath.Join(h.RunDir, RunKey("A"))
	data := []byte("user file\n")
	for _, tc := range []struct{ name, at, kind string }{
		{"config.json symlink", filepath.Join(sub, "config.json"), "symlink"},
		{"name.txt symlink", filepath.Join(sub, "name.txt"), "symlink"},
		{"marker symlink", filepath.Join(sub, hostFilesName), "symlink"},
		{"engine log symlink", engineLog, "symlink"},
		{"engine log junction", engineLog, "junction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(tmp, "ext", strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.Remove(tc.at); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if tc.kind == "junction" {
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("cmd", "/c", "mklink", "/J", tc.at, target).CombinedOutput(); err != nil {
					t.Fatalf("mklink /J: %v\n%s", err, out)
				}
			} else {
				writeBytes(t, target, data)
				if err := os.Symlink(target, tc.at); err != nil {
					t.Skipf("symlinks are not available: %v", err)
				}
			}
			l, err := Prepare(m, h)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if tc.kind != "junction" {
				sameBytes(t, target, data)
			}
			if fi, err := os.Lstat(tc.at); err == nil && !fi.Mode().IsRegular() {
				t.Fatalf("%s is still a reparse point", tc.name)
			}
			found := false
			for _, b := range l.Preserved {
				found = found || strings.HasPrefix(b, tc.at+".user-")
			}
			if !found {
				t.Fatalf("preserved %v, want %s.user-*.bak", l.Preserved, tc.at)
			}
		})
	}
}
