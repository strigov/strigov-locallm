//go:build darwin || linux

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func unixFile(t *testing.T, path, contents string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnixDefaults(t *testing.T) {
	home := filepath.Join(t.TempDir(), "100% local")
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", "/unused")
	t.Setenv("XDG_CONFIG_HOME", "")
	base := filepath.Join(home, ".config", "locallm")
	if runtime.GOOS == "darwin" {
		base = filepath.Join(home, "Library", "Application Support", "locallm")
	}
	if DefaultConfigPath() != filepath.Join(base, "locallm.yaml") {
		t.Fatalf("config path: %s", DefaultConfigPath())
	}
	c, err := Load(unixFile(t, DefaultConfigPath(), "", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"keys.txt": c.Server.APIKeysFile, "admin-key.txt": c.Server.AdminKeyFile,
		"state.json": c.Server.StateFile, "logs": c.Logging.Dir, "models.yaml": c.ModelsFile,
	} {
		if path != filepath.Join(base, name) {
			t.Errorf("%s: %q", name, path)
		}
	}
	if runtime.GOOS == "linux" {
		t.Setenv("XDG_CONFIG_HOME", home+"/conf")
		if DefaultConfigPath() != home+"/conf/locallm/locallm.yaml" {
			t.Fatalf("XDG_CONFIG_HOME: %s", DefaultConfigPath())
		}
	}
}

// Сохранение из панели, вариант и профиль, программа через ссылку как у Homebrew.
func TestUnixCatalogRoundTrip(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", "")
	bin := filepath.Join(base, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	target := unixFile(t, base+"/Cellar/llama-server", "", 0o700)
	if err := os.Symlink(target, bin+"/llama-server"); err != nil {
		t.Fatal(err)
	}
	root := base + "/models dir"
	model := unixFile(t, root+"/модель.gguf", "", 0o600)
	bias := unixFile(t, root+"/ru.json", "[[12,3],[18,false]]", 0o600)
	c, err := Load(unixFile(t, base+"/locallm.yaml", "", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	doc := &ModelsDoc{Version: 2,
		Runtimes: []DocRuntime{{ID: "l", Kind: KindLlama, Dir: bin, ModelsDirs: []string{root}}},
		Models: []DocModel{{ID: "m", Runtime: "l", Path: model, Profiles: []DocProfile{{Name: "long", Args: []string{"-c", "8192"}}},
			Variants: []DocVariant{{Name: "ru", LogitBiasFile: bias}}}},
	}
	if errs := CheckPanel(c, c.ModelsDoc, doc); errs != nil {
		t.Fatal(errs)
	}
	next, errs := c.WithModels(doc)
	if errs != nil {
		t.Fatal(errs)
	}
	tag, _, err := WriteFileAtomic(c.ModelsFile, EncodeModels(next.ModelsDoc), c.ModelsETag)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	m, v, ok := got.Resolve("m-long-ru")
	if !ok || !m.RT.Available || v == nil || v.Entries != 2 || m.ContextLength != 8192 ||
		got.Argv(m)[0] != bin+"/llama-server" || got.ModelsETag != tag || !slices.Equal(got.ClientIDs(), []string{"m", "m-ru", "m-long", "m-long-ru"}) {
		t.Fatalf("model %+v variant %+v IDs %v", m, v, got.ClientIDs())
	}
	changed := doc.clone()
	changed.Runtimes[0].Exe = "LLAMA-SERVER"
	if SameRuntimes(doc, changed) {
		t.Fatal("case-only change of executable accepted as the same program")
	}
}

func TestUnixImplicitRuntime(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", "")
	exe := unixFile(t, base+"/bin/llama-server", "", 0o600)
	unixFile(t, base+"/m.gguf", "", 0o600)
	cfg := unixFile(t, base+"/locallm.yaml", "llama:\n  server_exe: '%HOME%/bin/llama-server'\n", 0o600)
	unixFile(t, base+"/models.yaml", "version: 1\nmodels:\n  m:\n    path: '%HOME%/m.gguf'\n", 0o600)
	if _, err := Load(cfg); err == nil || !strings.Contains(err.Error(), "must be executable") {
		t.Fatalf("non-executable: %v", err)
	}
	if err := os.Chmod(exe, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	upgraded, errs := c.WithModelsFile(EncodeModels(c.ModelsDoc), true)
	if errs != nil || upgraded.Runtimes[0].Argv0 != exe || upgraded.ModelsDoc.Runtimes[0].Dir != "%HOME%/bin" {
		t.Fatalf("v1 to v2: %+v, %v", upgraded, errs)
	}
}

func TestUnixCanonicalBoundaries(t *testing.T) {
	base := t.TempDir()
	root := base + "/models"
	model := unixFile(t, root+"/m.gguf", "", 0o600)
	other := unixFile(t, base+"/models2/m.gguf", "", 0o600)
	if err := os.Mkdir(base+"/models2/sub", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base+"/models2/sub", root+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, base+"/alias"); err != nil {
		t.Fatal(err)
	}
	canon, problem := PanelFolder(root)
	if problem != "" || RootsKey([]string{root}) != RootsKey([]string{base + "/alias"}) {
		t.Fatalf("root %s: %s", canon, problem)
	}
	if is := checkPanelPath([]string{canon}, model); is != nil {
		t.Fatalf("model rejected: %+v", is)
	}
	for _, p := range []string{other, root + "/link/../m.gguf"} {
		if is := checkPanelPath([]string{canon}, p); is == nil || is.reason != reasonOutside {
			t.Errorf("outside %q: %+v", p, is)
		}
	}
	if _, err := Canonical(root + "/private-name"); err == nil || strings.Contains(err.Error(), "private-name") {
		t.Fatalf("canonical error: %v", err)
	}
	if !PathInsideDir(base+"/alias/new", root) || PathInsideDir(other, root) ||
		!PathInsideDir(root+"/link/../m.gguf", base+"/models2") ||
		!PathInsideDir(root+"/link/../new", base+"/models2") {
		t.Fatal("incorrect service folder boundary")
	}
	linked := base + "/another-name"
	if err := os.Link(model, linked); err != nil {
		t.Fatal(err)
	}
	if !hostDirSource(linked, []hostDir{{root, 1}}) {
		t.Fatal("hard link inside service directory ignored")
	}
	p := base + "/pipe"
	if err := unix.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readBiasList(p); err == nil {
		t.Fatal("accepted FIFO as a bias list")
	}
}
