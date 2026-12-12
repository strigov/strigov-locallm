package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

func runNewConfigScript(t *testing.T, args ...string) (string, error) {
	t.Helper()
	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "scripts", "new-config.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	psArgs := append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", scriptPath}, args...)
	cmd := exec.Command("powershell", psArgs...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestE2EInstallConfigVersion2(t *testing.T) {
	t.Run("default_exe_and_host_start", func(t *testing.T) {
		tmp := t.TempDir()
		appData := filepath.Join(tmp, "appdata")
		t.Setenv("LOCALAPPDATA", appData)

		cfgDir := filepath.Join(tmp, "cfg")
		llamaDir := filepath.Join(tmp, "llama")
		llamaExe := filepath.Join(llamaDir, "llama-server.exe")
		modelsDir := filepath.Join(tmp, "models")
		testutil.StubFile(t, llamaExe)
		if err := os.MkdirAll(modelsDir, 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", llamaExe, "-ModelsDir", modelsDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}

		modelsBytes, err := os.ReadFile(filepath.Join(cfgDir, "models.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		doc, errs := config.ParseModels(modelsBytes)
		if len(errs) > 0 {
			t.Fatalf("ParseModels errors: %v\n%s", errs, modelsBytes)
		}
		if doc.Version != 2 {
			t.Fatalf("models.yaml version=%d want 2", doc.Version)
		}
		if len(doc.Runtimes) != 1 {
			t.Fatalf("runtimes=%+v want 1", doc.Runtimes)
		}
		rt := doc.Runtimes[0]
		if rt.ID != "llama" || rt.Kind != config.KindLlama || rt.Dir != llamaDir || rt.Exe != "" || !reflect.DeepEqual(rt.ModelsDirs, []string{modelsDir}) {
			t.Fatalf("runtime=%+v want id=llama kind=llama dir=%q exe='' models_dirs=[%q]", rt, llamaDir, modelsDir)
		}
		if len(doc.Models) != 0 {
			t.Fatalf("models=%+v want empty", doc.Models)
		}

		cfgPath := filepath.Join(cfgDir, "locallm.yaml")
		c, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none", c.Warnings)
		}
		if c.DocVersion != 2 || len(c.Runtimes) != 1 || !c.Runtimes[0].Available {
			t.Fatalf("loaded config: version=%d runtimes=%+v", c.DocVersion, c.Runtimes)
		}

		// Start e2efault host with the generated config (free port and vram.source: none in an auxiliary copy
		// pointing models_file to the untouched models.yaml so we don't collide on port 8080).
		origCfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		listenAddr := fmt.Sprintf("127.0.0.1:%d", testutil.FreePort(t))
		llamaPort := testutil.FreePort(t)
		hostCfgText := strings.ReplaceAll(string(origCfg), "127.0.0.1:8080", listenAddr)
		hostCfgText = strings.ReplaceAll(hostCfgText, "port: 8081", fmt.Sprintf("port: %d", llamaPort))
		hostCfgText = strings.ReplaceAll(hostCfgText, "source: auto", "source: none")
		hostCfgText += fmt.Sprintf("\nmodels_file: '%s'\n", filepath.Join(cfgDir, "models.yaml"))
		hostCfgPath := filepath.Join(tmp, "host-locallm.yaml")
		if err := os.WriteFile(hostCfgPath, []byte(hostCfgText), 0o600); err != nil {
			t.Fatal(err)
		}

		p := startHost(t, []string{"--config", hostCfgPath})
		baseURL := "http://" + listenAddr
		schedtest.Eventually(t, 20*time.Second, func() bool {
			if p.exited() {
				return true
			}
			resp, err := e2eClient.Get(baseURL + "/health")
			if err != nil {
				return false
			}
			resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		})
		if p.exited() {
			t.Fatalf("locallm-host exited early (%d):\n%s", p.code, p.out.String())
		}

		adminKeyBytes, err := os.ReadFile(filepath.Join(p.appData, "locallm", "admin-key.txt"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(adminKeyBytes)), "\n")
		adminKey := strings.TrimSpace(lines[len(lines)-1])

		req, err := http.NewRequest(http.MethodGet, baseURL+"/api/admin/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+adminKey)
		resp, err := e2eClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		v := adminObject(t, resp, body, http.StatusOK)
		if v["version"] != float64(2) {
			t.Fatalf("GET /api/admin/models version=%v want 2", v["version"])
		}
		rts, ok := v["runtimes"].([]any)
		if !ok || len(rts) != 1 {
			t.Fatalf("GET /api/admin/models runtimes=%v want 1", v["runtimes"])
		}
		gotRT := rts[0].(map[string]any)
		if gotRT["id"] != "llama" || gotRT["kind"] != "llama" || gotRT["available"] != true {
			t.Fatalf("runtime view=%v want id=llama kind=llama available=true", gotRT)
		}
	})

	t.Run("custom_exe_name", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		llamaDir := filepath.Join(tmp, "llama")
		llamaExe := filepath.Join(llamaDir, "my-llama.exe")
		modelsDir := filepath.Join(tmp, "models")
		testutil.StubFile(t, llamaExe)
		if err := os.MkdirAll(modelsDir, 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", llamaExe, "-ModelsDir", modelsDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		modelsBytes, err := os.ReadFile(filepath.Join(cfgDir, "models.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		doc, errs := config.ParseModels(modelsBytes)
		if len(errs) > 0 {
			t.Fatalf("ParseModels: %v", errs)
		}
		if len(doc.Runtimes) != 1 || doc.Runtimes[0].Exe != "my-llama.exe" || doc.Runtimes[0].Dir != llamaDir {
			t.Fatalf("runtimes=%+v want dir=%q exe=my-llama.exe", doc.Runtimes, llamaDir)
		}
		c, err := config.Load(filepath.Join(cfgDir, "locallm.yaml"))
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none", c.Warnings)
		}
		if c.Runtimes[0].Exe != "my-llama.exe" || !c.Runtimes[0].Available {
			t.Fatalf("loaded runtime=%+v", c.Runtimes[0])
		}
	})

	t.Run("missing_paths_warn", func(t *testing.T) {
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir,
			"-LlamaExe", filepath.Join(tmp, "missing-llama", "llama-server.exe"),
			"-ModelsDir", filepath.Join(tmp, "missing-models"))
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "fix the runtime in the panel or in") {
			t.Fatalf("expected missing path warning, got:\n%s", out)
		}
	})

	t.Run("literal_percent_in_paths", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		llamaDir := filepath.Join(tmp, "llama %TMP% 100%")
		llamaExe := filepath.Join(llamaDir, "llama-server.exe")
		modelsDir := filepath.Join(tmp, "models %USERPROFILE% 50%")
		testutil.StubFile(t, llamaExe)
		if err := os.MkdirAll(modelsDir, 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", llamaExe, "-ModelsDir", modelsDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		modelsBytes, err := os.ReadFile(filepath.Join(cfgDir, "models.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(modelsBytes), "%%TMP%%") || !strings.Contains(string(modelsBytes), "%%USERPROFILE%%") {
			t.Fatalf("models.yaml did not escape %%:\n%s", modelsBytes)
		}
		c, err := config.Load(filepath.Join(cfgDir, "locallm.yaml"))
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none", c.Warnings)
		}
		if len(c.Runtimes) != 1 || !c.Runtimes[0].Available || c.Runtimes[0].Dir != llamaDir || !reflect.DeepEqual(c.Runtimes[0].ModelsDirs, []string{modelsDir}) {
			t.Fatalf("loaded runtime=%+v want dir=%q models_dirs=[%q]", c.Runtimes, llamaDir, modelsDir)
		}
	})
}

func TestE2EInstallUpgradeKeepsV1(t *testing.T) {
	t.Run("case_b_existing_locallm_no_models", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		customExe := filepath.Join(tmp, "tools", "llama b", "my-server.exe")
		customModelsDir := filepath.Join(tmp, "gguf")
		testutil.StubFile(t, customExe)
		if err := os.MkdirAll(customModelsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		origCfg := []byte(fmt.Sprintf(
			"server:\n  listen: 127.0.0.1:18080\n  api_keys_file: '%s'\nllama:\n  server_exe: '%s'\n  port: 18081\nmodels_dirs: ['%s']\n",
			filepath.Join(tmp, "keys.txt"), customExe, customModelsDir,
		))
		cfgPath := filepath.Join(cfgDir, "locallm.yaml")
		if err := os.WriteFile(cfgPath, origCfg, 0o600); err != nil {
			t.Fatal(err)
		}

		otherExe := filepath.Join(tmp, "other", "llama-server.exe")
		otherModels := filepath.Join(tmp, "other-models")
		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", otherExe, "-ModelsDir", otherModels)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		if !strings.Contains(strings.ToLower(out), "ignored") {
			t.Fatalf("expected warning that path parameters are ignored, got:\n%s", out)
		}

		gotCfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotCfg, origCfg) {
			t.Fatalf("locallm.yaml was modified:\ngot:\n%s\nwant:\n%s", gotCfg, origCfg)
		}

		modelsBytes, err := os.ReadFile(filepath.Join(cfgDir, "models.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		doc, errs := config.ParseModels(modelsBytes)
		if len(errs) > 0 {
			t.Fatalf("ParseModels: %v", errs)
		}
		if doc.Version != 1 || len(doc.Models) != 0 {
			t.Fatalf("models doc=%+v want version=1 empty models", doc)
		}

		c, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if c.DocVersion != 1 || len(c.Runtimes) != 1 || !c.Runtimes[0].Implicit || c.Runtimes[0].Argv0 != customExe {
			t.Fatalf("runtimes=%+v want implicit Argv0=%q", c.Runtimes, customExe)
		}
		wantDir, err := config.Canonical(customModelsDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.ModelsDirs) != 1 || !strings.EqualFold(c.ModelsDirs[0], wantDir) {
			t.Fatalf("models_dirs=%q want [%s]", c.ModelsDirs, wantDir)
		}
	})

	t.Run("case_c_existing_v1_models_no_locallm", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		llamaExe := filepath.Join(tmp, "llama", "llama-server.exe")
		modelsDir := filepath.Join(tmp, "models")
		testutil.StubFile(t, llamaExe)
		testutil.GGUF(t, filepath.Join(modelsDir, "tiny.gguf"), "llama", "", 8192)
		origModels := []byte(fmt.Sprintf("version: 1\nmodels:\n  tiny:\n    path: '%s'\n", filepath.Join(modelsDir, "tiny.gguf")))
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, origModels, 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", llamaExe, "-ModelsDir", modelsDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		gotModels, err := os.ReadFile(modelsPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotModels, origModels) {
			t.Fatalf("models.yaml was modified")
		}

		c, err := config.Load(filepath.Join(cfgDir, "locallm.yaml"))
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none", c.Warnings)
		}
		if c.DocVersion != 1 || c.Llama.ServerExe != llamaExe || len(c.Models) != 1 || c.Models[0].RT.Argv0 != llamaExe {
			t.Fatalf("loaded config=%+v models=%+v", c.Llama, c.Models)
		}
	})

	t.Run("case_c_existing_v1_literal_percent_in_paths", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		llamaDir := filepath.Join(tmp, "llama %TMP% 100%")
		llamaExe := filepath.Join(llamaDir, "llama-server.exe")
		modelsDir := filepath.Join(tmp, "models %USERPROFILE% 50%")
		testutil.StubFile(t, llamaExe)
		testutil.GGUF(t, filepath.Join(modelsDir, "tiny.gguf"), "llama", "", 8192)
		escapedModel := strings.ReplaceAll(filepath.Join(modelsDir, "tiny.gguf"), "%", "%%")
		origModels := []byte(fmt.Sprintf("version: 1\nmodels:\n  tiny:\n    path: '%s'\n", escapedModel))
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, origModels, 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir, "-LlamaExe", llamaExe, "-ModelsDir", modelsDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		cfgPath := filepath.Join(cfgDir, "locallm.yaml")
		cfgBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cfgBytes), "%%TMP%%") || !strings.Contains(string(cfgBytes), "%%USERPROFILE%%") {
			t.Fatalf("locallm.yaml did not escape %%:\n%s", cfgBytes)
		}

		c, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none", c.Warnings)
		}
		wantDir, err := config.Canonical(modelsDir)
		if err != nil {
			t.Fatal(err)
		}
		if c.DocVersion != 1 || c.Llama.ServerExe != llamaExe || !reflect.DeepEqual(c.ModelsDirs, []string{wantDir}) ||
			len(c.Models) != 1 || c.Models[0].RT.Argv0 != llamaExe {
			t.Fatalf("loaded config=%+v models_dirs=%q models=%+v", c.Llama, c.ModelsDirs, c.Models)
		}
	})

	t.Run("case_c_existing_v2_models_no_locallm", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		llamaDir := filepath.Join(tmp, "llama")
		modelsDir := filepath.Join(tmp, "models")
		testutil.StubFile(t, filepath.Join(llamaDir, "llama-server.exe"))
		testutil.GGUF(t, filepath.Join(modelsDir, "tiny.gguf"), "llama", "", 8192)
		origModels := []byte(fmt.Sprintf(
			"version: 2\nruntimes:\n  llama:\n    kind: llama\n    dir: '%s'\n    models_dirs: ['%s']\nmodels:\n  tiny:\n    runtime: llama\n    path: '%s'\n",
			llamaDir, modelsDir, filepath.Join(modelsDir, "tiny.gguf"),
		))
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, origModels, 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		gotModels, err := os.ReadFile(modelsPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotModels, origModels) {
			t.Fatalf("models.yaml was modified")
		}
		c, err := config.Load(filepath.Join(cfgDir, "locallm.yaml"))
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none (no K4 warnings)", c.Warnings)
		}
		if c.DocVersion != 2 || c.Llama.ServerExe != "" || len(c.Models) != 1 {
			t.Fatalf("loaded config: version=%d server_exe=%q models=%d", c.DocVersion, c.Llama.ServerExe, len(c.Models))
		}
	})

	t.Run("case_c_existing_v2_quoted_version_no_locallm", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "appdata"))
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		llamaDir := filepath.Join(tmp, "llama")
		modelsDir := filepath.Join(tmp, "models")
		testutil.StubFile(t, filepath.Join(llamaDir, "llama-server.exe"))
		testutil.GGUF(t, filepath.Join(modelsDir, "tiny.gguf"), "llama", "", 8192)
		origModels := []byte(fmt.Sprintf(
			"\"version\": 2\nruntimes:\n  llama:\n    kind: llama\n    dir: '%s'\n    models_dirs: ['%s']\nmodels:\n  tiny:\n    runtime: llama\n    path: '%s'\n",
			llamaDir, modelsDir, filepath.Join(modelsDir, "tiny.gguf"),
		))
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, origModels, 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir)
		if err != nil {
			t.Fatalf("new-config.ps1 failed: %v\n%s", err, out)
		}
		c, err := config.Load(filepath.Join(cfgDir, "locallm.yaml"))
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if len(c.Warnings) != 0 {
			t.Fatalf("warnings=%q want none (no K4 warnings)", c.Warnings)
		}
		if c.DocVersion != 2 || c.Llama.ServerExe != "" || len(c.Models) != 1 {
			t.Fatalf("loaded config: version=%d server_exe=%q models=%d", c.DocVersion, c.Llama.ServerExe, len(c.Models))
		}
	})

	t.Run("invalid_models_yaml_aborts_without_writing_locallm", func(t *testing.T) {
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, []byte("version: 3\nmodels: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runNewConfigScript(t, "-ConfigDir", cfgDir)
		if err == nil {
			t.Fatalf("expected failure on version: 3 models.yaml, got success:\n%s", out)
		}
		if !strings.Contains(out, "must be 1 or 2") {
			t.Fatalf("expected modelsversion error reason in output, got:\n%s", out)
		}
		if _, statErr := os.Stat(filepath.Join(cfgDir, "locallm.yaml")); !os.IsNotExist(statErr) {
			t.Fatalf("locallm.yaml must not be created when modelsversion fails (statErr=%v)", statErr)
		}
	})

	t.Run("race_does_not_overwrite_restored_locallm", func(t *testing.T) {
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		modelsPath := filepath.Join(cfgDir, "models.yaml")
		if err := os.WriteFile(modelsPath, []byte("version: 2\nruntimes: {}\nmodels: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		realGo, err := exec.LookPath("go")
		if err != nil {
			t.Fatal(err)
		}
		fakeBin := filepath.Join(tmp, "fakebin")
		if err := os.MkdirAll(fakeBin, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "locallm.yaml")
		restored := "# restored-during-version-check\n"
		// Wrapper go.cmd writes the restored locallm.yaml during the modelsversion call, then runs real go.
		wrapper := fmt.Sprintf("@echo off\r\necho # restored-during-version-check> \"%s\"\r\n\"%s\" %%*\r\n", cfgPath, realGo)
		if err := os.WriteFile(filepath.Join(fakeBin, "go.cmd"), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}

		scriptPath, err := filepath.Abs(filepath.Join("..", "..", "scripts", "new-config.ps1"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", scriptPath, "-ConfigDir", cfgDir)
		cmd.Env = withEnv(os.Environ(), "PATH="+fakeBin+";"+os.Getenv("PATH"))
		out, runErr := cmd.CombinedOutput()
		if runErr == nil {
			t.Fatalf("expected failure when locallm.yaml appears concurrently, got success:\n%s", out)
		}
		got, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(got)) != strings.TrimSpace(restored) {
			t.Fatalf("restored locallm.yaml was overwritten:\ngot:\n%s\nwant:\n%s", got, restored)
		}
		if tmps, _ := filepath.Glob(filepath.Join(cfgDir, "*.tmp")); len(tmps) != 0 {
			t.Fatalf("leftover temp files: %v", tmps)
		}
	})
}
