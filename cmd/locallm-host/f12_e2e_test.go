package main

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/testutil"
)

// F12 (Q8, общее правило §6.2): файл списка смещений модели Strata A по пути архива журнала её движка
// (<logging.dir>\strata-m-61.engine.log.1) не заменяется журналом при ротации. (а) Жёсткая ссылка на файл списка
// под именем архива, журнал больше logging.max_size_mib: штатная загрузка A через планировщик отказывает при Prepare,
// журнал не ротирован, файл списка цел байт в байт. (б) Путь файла списка внутри logging.dir: «Применить файл» — 422,
// файл цел.
func TestF12E2ERotationKeepsBiasFile(t *testing.T) {
	const msg = "file cannot be inside a host service directory"
	dir := t.TempDir()
	sd := filepath.Join(dir, "strata")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("t.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "T-Model",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	bias := []byte(`[[1,false],[2,-1.5]]`)
	biasPath := writeBiasJSON(t, filepath.Join(dir, "lists", "ru.json"), string(bias))
	baseModels := "version: 2\nruntimes:\n" +
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
		"    variants:\n      ru: {logit_bias_file: '" + biasPath + "'}\n" +
		"  b:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n"
	h := &strataHost{port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{
		Dir:         dir,
		Port:        h.port,
		NoServerExe: true,
		ModelsText:  baseModels,
	})
	logDir := filepath.Join(dir, "logs")
	engineLog := filepath.Join(logDir, "strata-m-61.engine.log") // ключ имени запуска "a"
	archive := engineLog + ".1"
	sameFile := func(t *testing.T, p string, want []byte) {
		t.Helper()
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s changed: err=%v got=%q", p, err, got)
		}
	}

	t.Run("a hard link at archive refused at load", func(t *testing.T) {
		if err := os.Link(biasPath, archive); err != nil {
			t.Fatal(err)
		}
		big := bytes.Repeat([]byte("L"), 10<<20+1) // logging.max_size_mib: 10
		if err := os.WriteFile(engineLog, big, 0o644); err != nil {
			t.Fatal(err)
		}
		resp, body, err := h.call(http.MethodPost, "/api/swap", `{"model":"a"}`, h.key)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"model_load_failed"`) ||
			!strings.Contains(string(body), "prepare: "+msg) {
			t.Fatalf("swap a: %v %v %s", err, resp, body)
		}
		if _, _, status := h.adminState(t, "a"); status != "failed" {
			t.Fatalf("status of a %q, want failed", status)
		}
		sameFile(t, biasPath, bias)
		sameFile(t, archive, bias)
		sameFile(t, engineLog, big)

		// Без ссылки та же загрузка проходит: отказ дал именно файл списка.
		if err := os.Remove(archive); err != nil {
			t.Fatal(err)
		}
		h.swap(t, "a")
		sameFile(t, biasPath, bias)
		if fi, err := os.Stat(archive); err != nil || fi.Size() != int64(len(big)) {
			t.Fatalf("engine log not rotated after the link is gone: err=%v", err)
		}
		h.swap(t, "b")
	})

	t.Run("b bias inside logging dir refused by apply file", func(t *testing.T) {
		inLogs := writeBiasJSON(t, filepath.Join(logDir, "strata-m-62.engine.log.1"), string(bias))
		modelsPath := filepath.Join(dir, "models.yaml")
		text := strings.ReplaceAll(strings.Replace(baseModels, biasPath, inLogs, 1), "{dir}", dir)
		if err := os.WriteFile(modelsPath, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, body := h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`)
		wantError(t, resp, body, http.StatusUnprocessableEntity, "config_invalid")
		if !strings.Contains(string(body), msg) || strings.Contains(string(body), "strata-m-62") {
			t.Fatalf("reload error=%s, want %q without paths", body, msg)
		}
		if ids := h.modelIDs(t); !slices.Equal(ids, []string{"a", "a-ru", "b"}) {
			t.Fatalf("/v1/models ids=%v, want [a a-ru b]", ids)
		}
		sameFile(t, inLogs, bias)
		sameFile(t, biasPath, bias)
	})
}

// F12 (Q17 а): жёсткая ссылка исходника ДРУГОЙ модели каталога под именем журнала движка модели b
// (<logging.dir>\strata-m-62.engine.log) — штатная загрузка b через планировщик отказывает при Prepare, исходник цел.
// Каталог супервизор получает явно: при старте (scheduler.New) и после «Применить файл» (Reconfigure) — модель c,
// добавленная файлом, тоже защищена.
func TestF12E2ECatalogSourceAtEngineLog(t *testing.T) {
	const msg = "file cannot be inside a host service directory"
	dir := t.TempDir()
	sd := filepath.Join(dir, "strata")
	testutil.FakeStrata(t, sd,
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("t.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "T-Model",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	bias := []byte(`[[1,false],[2,-1.5]]`)
	biasA := writeBiasJSON(t, filepath.Join(dir, "lists", "ru.json"), string(bias))
	biasC := writeBiasJSON(t, filepath.Join(dir, "lists", "en.json"), string(bias))
	baseModels := "version: 2\nruntimes:\n" +
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
		"    variants:\n      ru: {logit_bias_file: '" + biasA + "'}\n" +
		"  b:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n"
	h := &strataHost{port: testutil.FreePort(t)}
	h.e2eHost = startServingWith(t, testConf{
		Dir:         dir,
		Port:        h.port,
		NoServerExe: true,
		ModelsText:  baseModels,
	})
	engineLogB := filepath.Join(dir, "logs", "strata-m-62.engine.log") // ключ имени запуска "b"
	sameFile := func(t *testing.T, p string, want []byte) {
		t.Helper()
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s changed: err=%v got=%q", p, err, got)
		}
	}
	refused := func(t *testing.T) {
		t.Helper()
		resp, body, err := h.call(http.MethodPost, "/api/swap", `{"model":"b"}`, h.key)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "prepare: "+msg) {
			t.Fatalf("swap b: %v %v %s", err, resp, body)
		}
	}
	unlink := func(t *testing.T) {
		t.Helper()
		if err := os.Remove(engineLogB); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(engineLogB), 0o755); err != nil {
		t.Fatal(err)
	}
	unlink(t)
	if err := os.Link(biasA, engineLogB); err != nil {
		t.Fatal(err)
	}
	refused(t)
	sameFile(t, biasA, bias)
	unlink(t)
	h.swap(t, "b") // без ссылки b загружается: отказ дала именно ссылка
	h.swap(t, "a")
	sameFile(t, biasA, bias)

	// «Применить файл»: модель c с файлом списка en.json — каталог супервизора обновлён.
	text := strings.ReplaceAll(baseModels+"  c:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n"+
		"    variants:\n      en: {logit_bias_file: '"+biasC+"'}\n", "{dir}", dir)
	if err := os.WriteFile(filepath.Join(dir, "models.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp, body := h.admin(t, http.MethodPost, "/api/admin/models/reload", `{}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("reload: %v %s", resp, body)
	}
	unlink(t)
	if err := os.Link(biasC, engineLogB); err != nil {
		t.Fatal(err)
	}
	refused(t)
	sameFile(t, biasC, bias)
	unlink(t)
}

// F12 (Q17 б, Q22): host.log в logging.dir — жёсткая ссылка файла списка смещений модели: хост не стартует (ошибка
// конфига для поля файла списка, код 2) и не пишет в журнал, исходник цел байт в байт.
func TestF12E2EHostLogIsSourceRefused(t *testing.T) {
	const msg = "file cannot be inside a host service directory"
	f, s := newTestSys(t)
	dir := t.TempDir()
	testutil.FakeStrata(t, filepath.Join(dir, "strata"),
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("t.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "T-Model",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	bias := []byte(`[[1,false],[2,-1.5]]`)
	biasPath := writeBiasJSON(t, filepath.Join(dir, "lists", "ru.json"), string(bias))
	cfg := writeTestConfig(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
		"    variants:\n      ru: {logit_bias_file: '" + biasPath + "'}\n"})
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(biasPath, filepath.Join(dir, "logs", "host.log")); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--no-dialog", "--config", cfg}, s); code != 2 || !strings.Contains(f.stderr.String(), "models.a.variants.ru.logit_bias_file: "+msg) {
		t.Fatalf("exit code %d, stderr %q", code, f.stderr.String())
	}
	if got, err := os.ReadFile(biasPath); err != nil || !bytes.Equal(got, bias) {
		t.Fatalf("source changed: err=%v got=%q", err, got)
	}
}

// F12 (Q17, П1, Q23): стандартный logging.dir (%LOCALAPPDATA%\locallm\logs) — та же папка, что резервная
// диагностика reportFail. host.log там — жёсткая ссылка файла списка смещений: старт отказан (код 2), а резервная
// запись об отказе идёт в новый файл host-fail-<UTC>-<pid>.log — исходник и host.log целы байт в байт.
func TestF12E2EFallbackLogLinkedSourceIntact(t *testing.T) {
	f, s := newTestSys(t)
	dir := t.TempDir()
	testutil.FakeStrata(t, filepath.Join(dir, "strata"),
		testutil.WithFakeStrataExe(),
		testutil.WithFakeStrataRunConfig("t.json", map[string]any{
			"exe":        "component:strata-engine",
			"tokenizer":  `C:\Strata\tok`,
			"model_name": "T-Model",
			"args":       []string{"--max-context", "8192"},
		}),
	)
	bias := []byte(`[[1,false],[2,-1.5]]`)
	biasPath := writeBiasJSON(t, filepath.Join(dir, "lists", "ru.json"), string(bias))
	cfg := writeTestConfig(t, testConf{Dir: dir, NoServerExe: true, ModelsText: "version: 2\nruntimes:\n" +
		"  st:\n    kind: strata\n    dir: '{dir}\\strata'\n" +
		"models:\n  a:\n    runtime: st\n    path: '{dir}\\strata\\install\\t.json'\n" +
		"    variants:\n      ru: {logit_bias_file: '" + biasPath + "'}\n"})
	y, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	logLine := "  dir: '" + filepath.Join(dir, "logs") + "'\n"
	if !strings.Contains(string(y), logLine) {
		t.Fatalf("logging.dir line not found in %s", y)
	}
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(y), logLine, "", 1)), 0o644); err != nil { // logging.dir по умолчанию
		t.Fatal(err)
	}
	logs := filepath.Join(os.Getenv("LOCALAPPDATA"), "locallm", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(biasPath, filepath.Join(logs, "host.log")); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--no-dialog", "--config", cfg}, s); code != 2 {
		t.Fatalf("exit code %d, stderr %q", code, f.stderr.String())
	}
	if got, err := os.ReadFile(biasPath); err != nil || !bytes.Equal(got, bias) {
		t.Fatalf("source changed: err=%v got=%q", err, got)
	}
	if got, err := os.ReadFile(filepath.Join(logs, "host.log")); err != nil || !bytes.Equal(got, bias) {
		t.Fatalf("host.log changed: err=%v got=%q", err, got)
	}
	if b, _ := failLog(t, logs); !strings.Contains(b, "exit_code=2") {
		t.Fatalf("fallback log: %q", b)
	}
}

// F12 (Q23, §6.2): отказ старта до открытия журнала (битый YAML) при нестандартном logging.dir. Стандартный путь
// резервного журнала %LOCALAPPDATA%\locallm\logs\host.log — единственный экземпляр исходника пользователя (одно имя):
// резервная диагностика не дописывает в существующий файл — создаёт новый host-fail-<UTC>-<pid>.log; исходник цел
// байт в байт, путь нового файла — в окне.
func TestF12E2EFallbackLogNeverAppends(t *testing.T) {
	f, s := newTestSys(t)
	dir := t.TempDir()
	cfg := writeTestConfig(t, testConf{Dir: dir})
	y, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(y), filepath.Join(dir, "logs")) {
		t.Fatalf("logging.dir is standard in %s", y)
	}
	if err := os.WriteFile(cfg, append(y, []byte("\n: : bad yaml [\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(os.Getenv("LOCALAPPDATA"), "locallm", "logs")
	src := []byte(`[[1,false],[2,-1.5]]`)
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, "host.log"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--config", cfg}, s); code != 2 {
		t.Fatalf("exit code %d, stderr %q", code, f.stderr.String())
	}
	if got, err := os.ReadFile(filepath.Join(logs, "host.log")); err != nil || !bytes.Equal(got, src) {
		t.Fatalf("source changed: err=%v got=%q", err, got)
	}
	m, _ := filepath.Glob(filepath.Join(logs, "host-fail-*.log"))
	if len(m) != 1 {
		t.Fatalf("fail logs %v", m)
	}
	if b, err := os.ReadFile(m[0]); err != nil || !strings.Contains(string(b), "exit_code=2") {
		t.Fatalf("fail log: %v %q", err, b)
	}
	if len(f.dialogs) != 1 || !strings.Contains(f.dialogs[0], "Log: "+m[0]) {
		t.Fatalf("dialogs %q", f.dialogs)
	}
}
