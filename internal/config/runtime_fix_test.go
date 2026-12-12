//go:build windows

package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// saveFromPanel — первое сохранение из панели документа версии 1: тело без runtimes (шаг 5a), запись версии 2 и
// повторная сборка каталога из записанного файла.
func saveFromPanel(t *testing.T, c *Config) (*Config, []byte) {
	t.Helper()
	doc := c.ModelsDoc.clone()
	doc.Implicit, doc.Version = nil, 0
	if errs := CompleteV2Form(c.ModelsDoc, doc); errs != nil {
		t.Fatal(errs)
	}
	n, ferrs := c.WithModels(doc)
	if ferrs != nil {
		t.Fatal(ferrs)
	}
	data := EncodeModels(n.ModelsDoc)
	saved, errs := c.WithModelsFile(data, true)
	if errs != nil {
		t.Fatalf("%v\n%s", errs, data)
	}
	return saved, data
}

// Q1: llama.server_exe целиком или имя программы в переменной окружения — после первого сохранения рантайм llama
// доступен и argv[0] указывает на ту же программу.
func TestQ1ImplicitRuntimeFromEnvVar(t *testing.T) {
	dir := testEnv(t)
	exe := touch(t, filepath.Join(dir, "llama", "llama-server.exe"))
	t.Setenv("LOCALLM_Q1_EXE", exe)
	t.Setenv("LOCALLM_Q1_NAME", "llama-server.exe")
	models := "version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n"
	pct := touch(t, filepath.Join(dir, "a%b", "llama-server.exe")) // буквальный % в имени папки
	t.Setenv("LOCALLM_Q1_PCT", pct)
	// Сырая папка раскрывается в букву диска без разделителя: записывается раскрытая папка тома.
	t.Setenv("LOCALLM_Q1_DRIVE", "C:")
	if d, x := implicitDirExe(`%LOCALLM_Q1_DRIVE%\llama-server.exe`, `C:\llama-server.exe`); d != `C:\` || x != "llama-server.exe" {
		t.Fatalf("drive: %q %q", d, x)
	}
	for _, tc := range []struct{ name, serverExe, wantDir, wantExe string }{
		{"whole path", `%LOCALLM_Q1_EXE%`, filepath.Join(dir, "llama"), exe},
		{"percent in folder", `%LOCALLM_Q1_PCT%`, strings.ReplaceAll(filepath.Join(dir, "a%b"), "%", "%%"), pct},
		{"exe name", `%LOCALLM_TEST_DIR%\llama\%LOCALLM_Q1_NAME%`, `%LOCALLM_TEST_DIR%\llama`, exe},
		{"raw", `%LOCALLM_TEST_DIR%\llama\llama-server.exe`, `%LOCALLM_TEST_DIR%\llama`, exe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadWith(t, "llama:\n  server_exe: "+q(tc.serverExe)+"\n  default_args: []\n", models)
			if err != nil {
				t.Fatal(err)
			}
			saved, data := saveFromPanel(t, c)
			if !strings.Contains(string(data), "    dir: "+q(tc.wantDir)+"\n") || strings.Contains(string(data), "    exe:") {
				t.Fatalf("file:\n%s", data)
			}
			rt := saved.Runtimes[0]
			if !rt.Available || !strings.EqualFold(filepath.Clean(rt.Argv0), tc.wantExe) {
				t.Fatalf("runtime %+v", rt)
			}
			if got, want := saved.Argv(saved.Models[0]), c.Argv(c.Models[0]); !strings.EqualFold(got[0], want[0]) ||
				!reflect.DeepEqual(got[1:], want[1:]) {
				t.Fatalf("argv %q, before %q", got, want)
			}
		})
	}
}

// Q2: документ версии 2, а в locallm.yaml остались прежние ключи с ошибками (файл из default_args удалён, переменной
// окружения нет, папка моделей — файл) — старт с предупреждениями K4; переход обратно на версию 1 — ошибка полей.
func TestQ2V2IgnoresBrokenLegacyKeys(t *testing.T) {
	dir := testEnv(t)
	touch(t, filepath.Join(dir, "l2", "llama-server.exe"))
	locallm := "llama:\n  server_exe: '%LOCALLM_Q2_GONE%'\n  default_args: ['--mmproj', '%LOCALLM_TEST_DIR%\\gone.gguf']\n" +
		"models_dirs: ['%LOCALLM_TEST_DIR%\\model.gguf']\n"
	c, err := loadWith(t, locallm, "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: "+q(filepath.Join(dir, "l2"))+
		"\nmodels:\n  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"llama.server_exe is not used: runtimes are described in models.yaml (version 2)",
		"llama.default_args is not used: runtimes are described in models.yaml (version 2)",
		"models_dirs is not used: runtimes are described in models.yaml (version 2)",
	}
	if !reflect.DeepEqual(c.Warnings, want) {
		t.Fatalf("warnings %q", c.Warnings)
	}
	_, errs := c.WithModelsFile([]byte("version: 1\nmodels:\n  m:\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n"), true)
	wantErrs := []FieldError{
		{"llama.server_exe", msgLegacyInvalid},
		{"llama.default_args[1]", msgLegacyInvalid},
		{"models_dirs[0]", msgLegacyInvalid},
	}
	if !reflect.DeepEqual(errs, wantErrs) {
		t.Fatalf("back to version 1: %+v", errs)
	}
	if _, err := loadWith(t, locallm, "version: 1\n"); err == nil || !strings.Contains(err.Error(), "llama.server_exe") ||
		!strings.Contains(err.Error(), "llama.default_args[1]") || !strings.Contains(err.Error(), "models_dirs[0]") {
		t.Fatalf("version 1 start: %v", err)
	}
}

// Q2 (раунд 2): при старте с документом версии 2 прежние ключи не проверяются; когда их файлы вернулись, переход на
// версию 1 («Применить файл») проходит без перезапуска — ключи проверяются при переходе.
func TestQ2BackToV1AfterFilesReturn(t *testing.T) {
	dir := testEnv(t)
	touch(t, filepath.Join(dir, "l2", "llama-server.exe"))
	later := filepath.Join(dir, "later", "mm.gguf")
	locallm := "llama:\n  server_exe: '%LOCALLM_Q2B_EXE%'\n  default_args: ['--mmproj', " + q(later) + "]\n"
	c, err := loadWith(t, locallm, "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: "+q(filepath.Join(dir, "l2"))+
		"\nmodels:\n  m:\n    runtime: l\n    path: "+q(filepath.Join(dir, "model.gguf"))+"\n")
	if err != nil {
		t.Fatal(err)
	}
	v1 := []byte("version: 1\nmodels:\n  m:\n    path: " + q(filepath.Join(dir, "model.gguf")) + "\n")
	if _, errs := c.WithModelsFile(v1, true); len(errs) != 2 || errs[0].Field != "llama.server_exe" || errs[1].Field != "llama.default_args[1]" {
		t.Fatalf("files missing: %+v", errs)
	}
	t.Setenv("LOCALLM_Q2B_EXE", filepath.Join(dir, "llama-server.exe"))
	touch(t, later)
	n, errs := c.WithModelsFile(v1, true)
	if errs != nil {
		t.Fatalf("files returned: %+v", errs)
	}
	if got := n.Argv(n.Models[0]); got[0] != filepath.Join(dir, "llama-server.exe") || got[1] != "--mmproj" || got[2] != later {
		t.Fatalf("argv %q", got)
	}
}

// R6: ошибки прежних ключей не скрывают ошибки моделей того же документа версии 1.
func TestR6LegacyErrorsWithCatalogErrors(t *testing.T) {
	testEnv(t)
	_, err := loadWith(t, "llama:\n  server_exe: '%LOCALLM_R6_GONE%'\n", "version: 1\nmodels:\n  m:\n    path: 'relative.gguf'\n")
	if err == nil || !strings.Contains(err.Error(), "llama.server_exe: unknown environment variable") || !strings.Contains(err.Error(), "models.m.path") {
		t.Fatalf("err %v", err)
	}
}
