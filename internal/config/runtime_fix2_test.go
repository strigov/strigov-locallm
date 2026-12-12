//go:build windows

package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Q3: корень моделей задан через ссылку (junction) на другой локальный том. Владелец убирает этот корень — путь модели
// и файловый аргумент через ту же ссылку теряют исключение PV8. Другой том изображает подмена canonicalPath:
// <base>\link\... разрешается в X:\models\....
func TestQ3RemovedRootOnAnotherVolume(t *testing.T) {
	e := newPanelEnv(t)
	link := filepath.Join(e.base, "link")
	a := touch(t, filepath.Join(link, "a.gguf"))
	mm := touch(t, filepath.Join(link, "mm.gguf"))
	orig := canonicalPath
	t.Cleanup(func() { canonicalPath = orig })
	canonicalPath = func(p string) (string, error) {
		if rest, ok := cutPrefixFold(p, link); ok {
			return `X:\models` + rest, nil
		}
		return orig(p)
	}
	ref := &ModelsDoc{Version: 2, Runtimes: []DocRuntime{{ID: "l1", Kind: "llama", Dir: e.l1, ModelsDirs: []string{link, e.r2}}},
		Models: []DocModel{{ID: "m", Runtime: "l1", Path: a, Args: []string{"--mmproj", mm}}}}
	if errs := CheckPanel(e.c, ref, body(ref)); errs != nil {
		t.Fatalf("unchanged: %+v", errs)
	}
	d := body(ref)
	d.Runtimes[0].ModelsDirs = []string{e.r2}
	want := []FieldError{{"models[0].path", msgPanelOutside}, {"models[0].args[1]", "--mmproj: " + msgPanelOutside}}
	if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("root removed: %+v", errs)
	}
}

func cutPrefixFold(p, prefix string) (string, bool) {
	if len(p) >= len(prefix) && strings.EqualFold(p[:len(prefix)], prefix) {
		return p[len(prefix):], true
	}
	return "", false
}

// Q4: папка рантайма llama переименована вместе с проектором из его default_args — каталог собирается, рантайм
// недоступен; форма и пределы списка проверяются по-прежнему.
func TestQ4UnavailableRuntimeDefaultArgsFiles(t *testing.T) {
	dir := testEnv(t)
	gone := filepath.Join(dir, "gone")
	doc := func(args string) string {
		return "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: " + q(gone) + "\n    default_args: " + args +
			"\nmodels:\n  m:\n    runtime: l\n    path: " + q(filepath.Join(dir, "model.gguf")) + "\n"
	}
	c, err := loadWith(t, "", doc("['--mmproj', "+q(filepath.Join(gone, "mm.gguf"))+"]"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Runtimes) != 1 || c.Runtimes[0].Available || len(c.Models) != 1 {
		t.Fatalf("runtimes %+v", c.Runtimes)
	}
	for _, bad := range []struct{ args, want string }{
		{"['--mmproj', 'mm.gguf']", "runtimes.l.default_args[1]: --mmproj: value must be an absolute path"},
		{"['--mmproj']", "runtimes.l.default_args[0]: flag --mmproj needs a file path"},
		{"['--port', '1']", `runtimes.l.default_args[0]: flag "--port" is reserved for the host`},
	} {
		if _, err := loadWith(t, "", doc(bad.args)); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%s: %v", bad.args, err)
		}
	}
}

// fakeNetworkVolume — том Y: — сетевой диск (driveType), а папка <local> разрешается Canonical в Y:\share (ссылка на
// сетевую папку). Возвращает список путей, переданных canonicalPath.
func fakeNetworkVolume(t *testing.T, local string) *[]string {
	t.Helper()
	oldDT, oldCP := driveType, canonicalPath
	t.Cleanup(func() { driveType, canonicalPath = oldDT, oldCP })
	driveType = func(v string) uint32 {
		if strings.EqualFold(v, "Y:") {
			return windows.DRIVE_REMOTE
		}
		return oldDT(v)
	}
	var asked []string
	canonicalPath = func(p string) (string, error) {
		asked = append(asked, p)
		if local != "" {
			if rest, ok := cutPrefixFold(p, local); ok {
				return `Y:\share` + rest, nil
			}
		}
		return oldCP(p)
	}
	return &asked
}

// Q6: SameRuntimes не открывает присланную папку на сетевом диске (решение 403 и PV10 — без обращения к нему).
func TestQ6SameRuntimesDoesNotOpenNetworkDrive(t *testing.T) {
	e := newPanelEnv(t)
	asked := fakeNetworkVolume(t, "")
	ref := e.refDoc()
	d := body(ref)
	d.Runtimes[0].Dir = `Y:\llama`
	d.Runtimes[0].ModelsDirs = []string{`Y:\models`}
	if SameRuntimes(ref, d) {
		t.Fatal("same")
	}
	for _, p := range *asked {
		if strings.HasPrefix(strings.ToUpper(p), "Y:") {
			t.Fatalf("network folder opened: %q", *asked)
		}
	}
	same := body(ref)
	same.Runtimes[0].Dir = `Y:\llama`
	ref2 := ref.clone()
	ref2.Runtimes[0].Dir = `y:\LLAMA\`
	if !SameRuntimes(ref2, same) {
		t.Fatal("the same network folder written differently must compare equal")
	}
}

// Q7: PV10 проверяет том конечной папки (ссылка на сетевую папку); папка strata в файле на сетевом диске — ошибка;
// доверенная UNC-папка llama из файла по-прежнему принимается (K17).
func TestQ7FinalVolumeIsLocal(t *testing.T) {
	e := newPanelEnv(t)
	link := filepath.Join(e.base, "netlink")
	touch(t, filepath.Join(link, "llama-server.exe"))
	fakeNetworkVolume(t, link)
	d := body(e.refDoc())
	d.Runtimes = append(d.Runtimes, DocRuntime{ID: "n", Kind: "llama", Dir: link, ModelsDirs: []string{link}})
	want := []FieldError{{"runtimes.n.dir", msgPanelNetwork}, {"runtimes.n.models_dirs[0]", msgPanelNetwork}}
	if errs := CheckPanel(e.c, e.refDoc(), d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("panel: %+v", errs)
	}
	for _, dir := range []string{`Y:\strata`, link} {
		_, errs := (&Config{}).WithModels(&ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "s", Kind: "strata", Dir: dir}}})
		if !reflect.DeepEqual(errs, []FieldError{{"runtimes.s.dir", msgRuntimeDir}}) {
			t.Fatalf("strata %s: %+v", dir, errs)
		}
	}
}

// Q8: первое сохранение документа версии 1 с доверенным UNC-корнем models_dirs — корень не считается удалённым,
// модель под ним сохраняется. Сеть не трогается: canonicalPath для \\srv\share подменён.
func TestQ8FirstSaveKeepsTrustedUNCRoot(t *testing.T) {
	e := newPanelEnv(t)
	oldCP := canonicalPath
	t.Cleanup(func() { canonicalPath = oldCP })
	canonicalPath = func(p string) (string, error) {
		if isUNC(p) {
			return filepath.Clean(p), nil
		}
		return oldCP(p)
	}
	root := `\\srv\share\models`
	c := &Config{ModelsDirs: []string{root}}
	ref := &ModelsDoc{Version: 1, Implicit: &DocRuntime{ID: "llama", Kind: "llama", Dir: e.l1, ModelsDirs: []string{root}, DefaultArgs: &[]string{}},
		Models: []DocModel{{ID: "m", Path: root + `\a.gguf`, Args: []string{"--mmproj", root + `\mm.gguf`}}}}
	d := ref.clone()
	d.Implicit, d.Version = nil, 0
	if errs := CompleteV2Form(ref, d); errs != nil {
		t.Fatal(errs)
	}
	if errs := CheckPanel(c, ref, d); errs != nil {
		t.Fatalf("first save: %+v", errs)
	}
	d.Runtimes[0].ModelsDirs = nil
	want := []FieldError{{"models[0].path", msgPanelOutside}, {"models[0].args[1]", "--mmproj: " + msgPanelOutside}}
	if errs := CheckPanel(c, ref, d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("root removed: %+v", errs)
	}
}

// Q10: файловый аргумент модели задан переменной с группой путей (--lora a,b). Владелец убирает корень, в который ведёт
// одна из частей, — исключение PV8 снимается, и значение проверяется правилами панели.
func TestQ10RemovedRootThroughEnvVarList(t *testing.T) {
	e := newPanelEnv(t)
	t.Setenv("LOCALLM_Q10_LORAS", e.a2+","+e.a1)
	ref := e.refDoc(DocModel{ID: "m", Runtime: "l1", Path: e.b2, Args: []string{"--lora", "%LOCALLM_Q10_LORAS%"},
		Profiles: []DocProfile{{Name: "p", Args: []string{"--lora", "%LOCALLM_Q10_LORAS%"}}}})
	if errs := CheckPanel(e.c, ref, body(ref)); errs != nil {
		t.Fatalf("unchanged: %+v", errs)
	}
	d := body(ref)
	d.Runtimes[0].ModelsDirs = []string{e.r2}
	want := []FieldError{{"models[0].args[1]", msgPanelEnv}, {"models[0].profiles[0].args[1]", msgPanelEnv}}
	if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("root removed: %+v", errs)
	}
}

// Q11: неизменённый ручной default_args рантайма с файловым аргументом в убранном корне теряет исключение PV8 и
// проверяется правилами PV10.
func TestQ11DefaultArgsInRemovedRoot(t *testing.T) {
	e := newPanelEnv(t)
	ref := e.refDoc()
	ref.Runtimes[0].DefaultArgs = &[]string{"--mmproj", e.a1, "--log-file", "x"}
	if errs := CheckPanel(e.c, ref, body(ref)); errs != nil {
		t.Fatalf("unchanged: %+v", errs)
	}
	d := body(ref)
	d.Runtimes[0].ModelsDirs = []string{e.r2}
	want := []FieldError{{"runtimes.l1.default_args[2]", "flag --log-file cannot be set from the panel; edit models.yaml by hand"}}
	if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
		t.Fatalf("root removed: %+v", errs)
	}
}

// Q6 (раунд 2): новые значения папок PV9 не открываются до проверок текста PV4/PV7 (в том числе %VAR% из запроса);
// неизменённое доверенное значение с %VAR% по-прежнему равно себе.
func TestQ6SameRuntimesChecksTextBeforeOpening(t *testing.T) {
	e := newPanelEnv(t)
	t.Setenv("LOCALLM_Q6_BASE", e.base)
	oldCP := canonicalPath
	t.Cleanup(func() { canonicalPath = oldCP })
	var asked []string
	canonicalPath = func(p string) (string, error) { asked = append(asked, p); return oldCP(p) }
	ref := e.refDoc()
	ref.Runtimes[1].Dir = "%LOCALLM_Q6_BASE%" + string(filepath.Separator) + "l2"
	if !SameRuntimes(ref, body(ref)) {
		t.Fatal("unchanged trusted %VAR% value must be the same")
	}
	fresh := filepath.Join(e.base, "l1new") // новое значение — своя папка, чтобы отличить её от папок опорного
	touch(t, filepath.Join(fresh, "llama-server.exe"))
	if d := body(ref); func() bool { d.Runtimes[0].Dir = fresh; return SameRuntimes(ref, d) }() {
		t.Fatal("a new plain folder must differ")
	}
	for _, bad := range []string{"%LOCALLM_Q6_BASE%" + string(filepath.Separator) + "l1new", fresh + ":ads", `\\?\` + fresh} {
		d := body(ref)
		d.Runtimes[0].Dir = bad
		asked = nil
		if SameRuntimes(ref, d) {
			t.Fatalf("%s: same", bad)
		}
		for _, p := range asked {
			if strings.Contains(strings.ToLower(p), "l1new") {
				t.Fatalf("%s: new value opened: %q", bad, asked)
			}
		}
	}
}
