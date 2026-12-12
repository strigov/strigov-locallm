package control

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

var local = Actor{Kind: KindAdmin, Session: "11112222", Local: true}

// llamaDir — папка рантайма llama с заглушкой llama-server.exe во временном каталоге теста.
func llamaDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "llama")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server.exe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// v2Host — models.yaml версии 2: рантаймы llama (папки моделей — каталог моделей) и b, модели a, b рантайма llama.
func v2Host(t *testing.T) testutil.HostOptions {
	l1, l2 := llamaDir(t), llamaDir(t)
	return testutil.HostOptions{DefaultModel: "a", Stubs: []string{"a.gguf", "b.gguf", "c.gguf"}, ModelsText: "version: 2\nruntimes:\n" +
		"  llama:\n    kind: llama\n    dir: '" + l1 + "'\n    models_dirs: ['{models}']\n    default_args: []\n" +
		"  b:\n    kind: llama\n    dir: '" + l2 + "'\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n    args: ['-c', '8192']\n" +
		"  b:\n    runtime: llama\n    path: '{models}\\b.gguf'\n    args: ['-c', '4096']\n"}
}

// fileDoc — models.yaml на диске, разобранный ParseModels.
func (r *rig) fileDoc() *config.ModelsDoc {
	r.t.Helper()
	d, errs := config.ParseModels([]byte(readFile(r.t, r.h.ModelsFile)))
	if errs != nil {
		r.t.Fatal(errs)
	}
	return d
}

// countingSched — планировщик, считающий вызовы Reconfigure.
type countingSched struct {
	Scheduler
	mu sync.Mutex
	n  int
}

func (s *countingSched) Reconfigure(m []config.Model, check bool) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.Scheduler.Reconfigure(m, check)
}

func (s *countingSched) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// ПР7: Actor.Local — только у сессии по одноразовому коду; ключ как Bearer и сессия по ключу — false.
func TestAuthLocalSession(t *testing.T) {
	a, _ := newTestAuth()
	token, _, err := a.Login(a.MintOTP(t0), "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if actor, err := a.Check(token, t0); err != nil || !actor.Local || actor.Kind != KindAdmin || len(actor.Session) != 8 {
		t.Fatalf("otp session: %+v %v", actor, err)
	}
	keyToken, _, err := a.Login("", testAdminKey, t0)
	if err != nil {
		t.Fatal(err)
	}
	if actor, err := a.Check(keyToken, t0); err != nil || actor.Local || len(actor.Session) != 8 {
		t.Fatalf("admin key session: %+v %v", actor, err)
	}
	if actor, err := a.Check(testAdminKey, t0); err != nil || actor.Local || actor.Session != "" {
		t.Fatalf("admin key as Bearer: %+v %v", actor, err)
	}
}

// ПР5: литерал ModelsDoc{Models: …} к документу версии 2 — рантаймы и привязки в файле прежние.
func TestPutRuntimesOmittedByDefault(t *testing.T) {
	r := newRig(t, v2Host(t))
	before := r.fileDoc()
	if _, err := r.ctl.PutModels(admin, r.etag(), doc(r.model("a", "a.gguf", "-c", "16384"), r.model("b", "b.gguf"))); err != nil {
		t.Fatal(err)
	}
	after := r.fileDoc()
	if !reflect.DeepEqual(after.Runtimes, before.Runtimes) || after.Models[0].Runtime != "llama" || after.Models[1].Runtime != "llama" ||
		!reflect.DeepEqual(after.Models[0].Args, []string{"-c", "16384"}) {
		t.Fatalf("file %+v", after)
	}
	if strings.Contains(r.log.String(), "runtimes changed") {
		t.Fatal("runtimes changed logged")
	}
}

// ПР5, §5.5 п. 17: RuntimesSet и пустой раздел — явное удаление рантаймов; модель удалённого рантайма — 422.
func TestPutRuntimesExplicitEmpty(t *testing.T) {
	o := v2Host(t)
	o.DefaultModel = ""
	r := newRig(t, o)
	etag, before := r.etag(), readFile(t, r.h.ModelsFile)
	d := &config.ModelsDoc{RuntimesSet: true, Runtimes: []config.DocRuntime{}, Models: []config.DocModel{r.model("a", "a.gguf")}}
	_, err := r.ctl.PutModels(local, etag, d)
	var inv *InvalidError
	if !errors.As(err, &inv) || !reflect.DeepEqual(inv.Details, []config.FieldError{{Field: "models[0].runtime", Message: "runtime is not defined in runtimes"}}) {
		t.Fatalf("model of a removed runtime: %v", err)
	}
	if readFile(t, r.h.ModelsFile) != before || r.etag() != etag {
		t.Fatal("file changed")
	}
	if _, err := r.ctl.PutModels(admin, etag, &config.ModelsDoc{RuntimesSet: true, Runtimes: []config.DocRuntime{}}); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("admin key: %v", err)
	}
	if _, err := r.ctl.PutModels(local, etag, &config.ModelsDoc{RuntimesSet: true, Runtimes: []config.DocRuntime{}}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, r.h.ModelsFile); !strings.HasSuffix(got, "version: 2\nruntimes: {}\nmodels: {}\n") {
		t.Fatalf("file:\n%s", got)
	}
	if len(r.live.Load().Runtimes) != 0 || len(r.live.Load().Models) != 0 {
		t.Fatalf("live %+v", r.live.Load().Runtimes)
	}
	if log := r.log.String(); !strings.Contains(log, `msg="runtimes changed" actor=admin_api added="" removed=llama,b changed=""`) {
		t.Fatalf("log:\n%s", log)
	}
}

// ПР6: опорный документ с диска вместе с Version и Implicit, в обе стороны.
func TestPutV2FormRefVersionFromDisk(t *testing.T) {
	t.Run("live version 1, disk version 2", func(t *testing.T) {
		r := newRig(t, defaultHost())
		v2 := v2Host(t)
		r.h.WriteModelsText(t, v2.ModelsText)
		etag, before := r.etag(), readFile(t, r.h.ModelsFile)
		_, err := r.ctl.PutModels(admin, etag, doc(r.model("c", "c.gguf")))
		var inv *InvalidError
		if !errors.As(err, &inv) || !reflect.DeepEqual(inv.Details, []config.FieldError{{Field: "models[0].runtime", Message: "runtime is required"}}) {
			t.Fatalf("err %v", err)
		}
		if readFile(t, r.h.ModelsFile) != before || r.etag() != etag {
			t.Fatal("file changed")
		}
	})
	t.Run("live version 2, disk version 1 with server_exe", func(t *testing.T) {
		r := newRig(t, v2Host(t))
		r.h.WriteModels(t, twoModels)
		if _, err := r.ctl.PutModels(admin, r.etag(), doc(r.model("a", "a.gguf"), r.model("c", "c.gguf"))); err != nil {
			t.Fatal(err)
		}
		d := r.fileDoc()
		exe := r.cfg.Llama.ServerExeSource // у конфига версии 2 прежние ключи не раскрываются (Q2)
		if len(d.Runtimes) != 1 || d.Runtimes[0].ID != "llama" || d.Runtimes[0].Dir != filepath.Dir(exe) ||
			d.Runtimes[0].Exe != filepath.Base(exe) || d.Models[1].ID != "c" || d.Models[1].Runtime != "llama" {
			t.Fatalf("file %+v", d)
		}
	})
}

// ПР6: пустой документ версии 1 без llama.server_exe — модель без runtime получает 422, файл и ETag прежние.
func TestPutV2FormNoImplicitRuntime(t *testing.T) {
	r := newRig(t, testutil.HostOptions{NoServerExe: true, ModelsText: "version: 1\n", Stubs: []string{"a.gguf"}})
	etag, before := r.etag(), readFile(t, r.h.ModelsFile)
	_, err := r.ctl.PutModels(local, etag, doc(r.model("a", "a.gguf")))
	var inv *InvalidError
	if !errors.As(err, &inv) || !reflect.DeepEqual(inv.Details, []config.FieldError{{Field: "models[0].runtime", Message: "runtime is required"}}) {
		t.Fatalf("err %v", err)
	}
	if readFile(t, r.h.ModelsFile) != before || r.etag() != etag || r.live.Load().DocVersion != 1 {
		t.Fatal("file changed")
	}
}

// ПР7, PV9: изменённый раздел runtimes от сессии не с ПК — ErrLocalOnly, Reconfigure не вызывался, файл не писался.
func TestPutRuntimesLocalOnly(t *testing.T) {
	r := newRig(t, defaultHost())
	cs := &countingSched{Scheduler: r.sched}
	ctl := New(Options{Live: r.live, Sched: cs, Logs: r.b, Cache: gguf.NewCache(0), Log: r.ctl.log})
	etag, before := r.etag(), readFile(t, r.h.ModelsFile)
	ref := r.cfg.ModelsDoc
	changed := func() *config.ModelsDoc {
		d := &config.ModelsDoc{RuntimesSet: true, Runtimes: []config.DocRuntime{*ref.Implicit, {ID: "n", Kind: "llama", Dir: llamaDir(t)}},
			Models: []config.DocModel{r.model("a", "a.gguf", "-c", "8192"), r.model("b", "b.gguf", "-c", "4096")}}
		return d
	}
	for _, a := range []Actor{admin, {Kind: KindAdmin}} {
		if _, err := ctl.PutModels(a, etag, changed()); !errors.Is(err, ErrLocalOnly) {
			t.Fatalf("%+v: %v", a, err)
		}
	}
	// Только регистр папки — тот же раздел: сессии по ключу разрешено.
	same := &config.ModelsDoc{RuntimesSet: true, Runtimes: []config.DocRuntime{*ref.Implicit}, Models: changed().Models}
	same.Runtimes[0].Dir = strings.ToUpper(same.Runtimes[0].Dir)
	if !config.SameRuntimes(ref, same) {
		t.Fatal("case-only change differs")
	}
	if cs.calls() != 0 || readFile(t, r.h.ModelsFile) != before || r.etag() != etag {
		t.Fatal("Reconfigure called or file written")
	}
	if log := r.log.String(); !strings.Contains(log, "code=local_session_required") {
		t.Fatalf("log:\n%s", log)
	}
	res, err := ctl.PutModels(admin, etag, same) // R4: регистр папки — сессии по ключу разрешено
	if err != nil || cs.calls() != 1 {
		t.Fatalf("case-only change from a key session: %v, calls %d", err, cs.calls())
	}
	if _, err := ctl.PutModels(local, res.ETag, changed()); err != nil {
		t.Fatal(err)
	}
	if d := r.fileDoc(); len(d.Runtimes) != 2 || d.Runtimes[1].ID != "n" || cs.calls() != 2 {
		t.Fatalf("file %+v calls %d", d, cs.calls())
	}
	if log := r.log.String(); !strings.Contains(log, `msg="runtimes changed" actor=admin_api added=n removed="" changed=""`) {
		t.Fatalf("log:\n%s", log)
	}
}

// ПР8: заголовки GGUF читаются только у доступных моделей llama (Warm, предупреждения, info).
func TestStrataModelsSkipGGUF(t *testing.T) {
	l := llamaDir(t)
	h := testutil.HostOptions{Stubs: []string{"a.gguf", "b.gguf"}}
	h.ModelsText = "version: 2\nruntimes:\n  llama:\n    kind: llama\n    dir: '" + l + "'\n    models_dirs: ['{models}']\n" +
		"  s:\n    kind: strata\n    dir: '{dir}\\strata'\n  gone:\n    kind: llama\n    dir: '{dir}\\gone'\n" +
		"models:\n  a:\n    runtime: llama\n    path: '{models}\\a.gguf'\n  f:\n    runtime: s\n    path: '{dir}\\strata\\f.json'\n" +
		"    args: ['--max-context', '8192']\n  g:\n    runtime: gone\n    path: '{models}\\b.gguf'\n"
	hd := testutil.NewHostDir(t, testutil.HostOptions{Stubs: h.Stubs})
	testutil.FakeStrata(t, filepath.Join(hd.Dir, "strata"))
	testutil.RunConfig(t, filepath.Join(hd.Dir, "strata", "f.json"), []string{"--kv", "int8"}, false)
	hd.WriteModelsText(t, h.ModelsText)
	cfg, err := config.Load(hd.Config)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	ctl := New(Options{Live: config.NewLive(cfg), Cache: gguf.NewCache(0),
		HeaderGet: func(c *gguf.Cache, ctx context.Context, p string) (gguf.Info, error) {
			mu.Lock()
			got = append(got, p)
			mu.Unlock()
			return c.Get(ctx, p)
		}})
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Clone(got)
		got = nil
		return out
	}
	want := []string{filepath.Join(hd.ModelsDir, "a.gguf")}
	ctl.Warm(nil, cfg)
	schedtest.Eventually(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) > 0 })
	time.Sleep(50 * time.Millisecond)
	if c := calls(); !reflect.DeepEqual(c, want) {
		t.Fatalf("Warm read %q", c)
	}
	v := ctl.Models(context.Background())
	if c := calls(); !reflect.DeepEqual(c, want) { // предупреждения и info модели a из одного чтения
		t.Fatalf("Models read %q", c)
	}
	if len(v.Models) != 3 || v.Models[0].Info == nil || v.Models[1].Info != nil || v.Models[2].Info != nil ||
		len(v.Models[1].Warnings) != 0 || len(v.Models[2].Warnings) != 0 {
		t.Fatalf("view %+v", v.Models)
	}
	var ids [][2]string
	for _, r := range v.Runtimes {
		ids = append(ids, [2]string{r.ID, r.Kind})
	}
	if v.Models[0].Runtime != "llama" || v.Models[1].Runtime != "s" || v.Models[2].Runtime != "gone" ||
		!reflect.DeepEqual(ids, [][2]string{{"llama", "llama"}, {"s", "strata"}, {"gone", "llama"}}) {
		t.Fatalf("runtimes %+v / %+v", v.Models, v.Runtimes)
	}
	ws := ctl.checkModels(context.Background(), cfg)
	if len(ws) != 3 || len(ws[1].warnings) != 0 || len(ws[2].warnings) != 0 {
		t.Fatalf("warnings %+v", ws)
	}
	if c := calls(); !reflect.DeepEqual(c, want) {
		t.Fatalf("checkModels read %q", c)
	}
}

// recSched — планировщик, запоминающий каталоги Reconfigure.
type recSched struct {
	Scheduler
	mu   sync.Mutex
	cats [][]config.Model
}

func (s *recSched) Reconfigure(m []config.Model, check bool) error {
	s.mu.Lock()
	s.cats = append(s.cats, m)
	s.mu.Unlock()
	return s.Scheduler.Reconfigure(m, check)
}

// biasHost — models.yaml версии 2: рантайм llama с моделью a и вариантом ru (файл списка ru.json в каталоге моделей,
// 2 пары).
func biasHost(t *testing.T) testutil.HostOptions {
	o := v2Host(t)
	o.ModelsText = strings.Replace(o.ModelsText, "    args: ['-c', '8192']\n",
		"    args: ['-c', '8192']\n    variants:\n      ru: {logit_bias_file: '{models}\\ru.json'}\n", 1)
	return o
}

func writeBias(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// §10.3: шов afterReconfigure — после шага 8 (каталог автомата уже новый), до шага 9 (файл ещё прежний, live прежний).
func TestPutAfterReconfigureSeam(t *testing.T) {
	r := newRig(t, v2Host(t))
	before := readFile(t, r.h.ModelsFile)
	called := 0
	r.ctl.afterReconfigure = func() {
		called++
		if s := r.sched.Snapshot(); !slices.ContainsFunc(s.Catalog, func(m config.Model) bool { return m.ID == "c" }) {
			t.Error("catalog of the scheduler has no c in the seam")
		}
		if readFile(t, r.h.ModelsFile) != before {
			t.Error("models.yaml is already written in the seam")
		}
		if _, ok := r.live.Load().Model("c"); ok {
			t.Error("live already has c in the seam")
		}
	}
	d := r.fileDoc()
	d.Models = append(d.Models, config.DocModel{ID: "c", Runtime: "llama", Path: filepath.Join(r.h.ModelsDir, "c.gguf")})
	if _, err := r.ctl.PutModels(local, r.etag(), d); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("seam called %d times", called)
	}
	opt := New(Options{Live: r.live, Sched: r.sched, AfterReconfigure: func() { called = 100 }})
	opt.afterReconfigure()
	if called != 100 {
		t.Fatal("Options.AfterReconfigure is not the seam")
	}
}

// §10.3 шаг 10: автомат не держит списков смещений — каталог Reconfigure без вариантов (PUT, откат, «Применить
// файл»); live — с вариантами и списками.
func TestPutReleasesBiasLists(t *testing.T) {
	o := biasHost(t)
	h := testutil.NewHostDir(t, o)
	writeBias(t, filepath.Join(h.ModelsDir, "ru.json"), "[[1, false], [2, -5]]")
	r := newRigAt(t, h)
	rs := &recSched{Scheduler: r.sched}
	r.ctl.sched = rs
	// каталог автомата — по его Snapshot: варианты убирает сам планировщик (cloneCatalog), а не контроллер
	noVariants := func(what string) {
		t.Helper()
		cat := r.sched.Snapshot().Catalog
		if len(cat) != 2 || cat[0].ID != "a" {
			t.Fatalf("%s: catalog %+v", what, cat)
		}
		for _, m := range cat {
			if m.Variants != nil {
				t.Fatalf("%s: %s keeps variants", what, m.ID)
			}
		}
	}
	noVariants("start")
	if _, err := r.ctl.PutModels(local, r.etag(), r.fileDoc()); err != nil {
		t.Fatal(err)
	}
	noVariants("PUT")
	if _, err := r.ctl.ReloadModels(admin); err != nil {
		t.Fatal(err)
	}
	noVariants("reload")
	r.ctl.writeFile = func(string, []byte, string) (string, string, error) { return "", "", errors.New("disk full") }
	if _, err := r.ctl.PutModels(local, r.etag(), r.fileDoc()); err == nil {
		t.Fatal("write failure accepted")
	}
	noVariants("rollback")
	if len(rs.cats) != 4 { // PUT, «Применить файл», PUT и его откат
		t.Fatalf("%d Reconfigure calls", len(rs.cats))
	}
	m, _ := r.live.Load().Model("a")
	if len(m.Variants) != 1 || string(m.Variants[0].Bias) != "[[1,false],[2,-5]]" {
		t.Fatalf("live variants %+v", m.Variants)
	}
}

// §10.3, §5.8: «Применить файл» при прежнем ETag перечитывает списки и доступность рантаймов и пишет строки журнала
// runtime available / unavailable и bias list loaded.
func TestReloadRereadsListsAndRuntimes(t *testing.T) {
	o := biasHost(t)
	h := testutil.NewHostDir(t, o)
	ru := filepath.Join(h.ModelsDir, "ru.json")
	writeBias(t, ru, "[[1, false], [2, -5]]")
	r := newRigAt(t, h)
	etag := r.etag()
	writeBias(t, ru, "[[7, 3]]")
	bDir := r.cfg.Runtimes[1].Dir
	if err := os.Rename(bDir, bDir+"-gone"); err != nil {
		t.Fatal(err)
	}
	res, err := r.ctl.ReloadModels(admin)
	if err != nil || res.ETag != etag {
		t.Fatalf("reload %+v %v (etag before %s)", res, err, etag)
	}
	m, _ := r.live.Load().Model("a")
	if string(m.Variants[0].Bias) != "[[7,3]]" {
		t.Fatalf("bias %s", m.Variants[0].Bias)
	}
	if b, _ := r.live.Load().Runtime("b"); b.Available {
		t.Fatal("runtime b is still available")
	}
	logs := r.log.String()
	for _, want := range []string{`msg="runtime available" runtime=llama kind=llama`, `msg="runtime unavailable" runtime=b kind=llama`,
		`msg="bias list loaded" file=` + ru + ` entries=1 bytes=7`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("no %q in log:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "7, 3") || strings.Contains(logs, "[[7,3]]") {
		t.Fatal("list content in the log")
	}
}

// ProbeRuntime: сессия не с ПК — ErrLocalOnly; suggestRuntimeID — правило имени и свободное имя.
func TestProbeRuntimeRules(t *testing.T) {
	r := newRig(t, v2Host(t))
	if _, err := r.ctl.ProbeRuntime(admin, llamaDir(t)); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("not local: %v", err)
	}
	rts := []config.Runtime{{ID: "llama"}, {ID: "llama-2"}, {ID: "strata-q4"}}
	for in, want := range map[string]string{"llama": "llama-3", "Strata-Q4": "strata-q4-2", "My Strata (new)": "my-strata-new-",
		"__x": "x", "Папка": "strata", strings.Repeat("a", 40): strings.Repeat("a", 32)} {
		if got := suggestRuntimeID(in, "strata", rts); got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
	}
}

// §10.5, §14: BrowseFolder — только сессия с ПК (до вызова диалога), один диалог сразу (второй — ErrDialogOpen), отмена —
// "", обрыв запроса — ошибка контекста без пути, диалогу передаётся контекст запроса; строка журнала folder dialog.
func TestBrowseFolder(t *testing.T) {
	type call struct {
		ctx   context.Context
		start string
	}
	calls := make(chan call, 4)
	reply := make(chan string, 4)
	var logBuf strings.Builder
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logBuf.Write(p)
	}), nil))
	ctl := New(Options{Live: config.NewLive(&config.Config{}), Log: logger,
		PickFolder: func(ctx context.Context, start string) (string, error) {
			calls <- call{ctx, start}
			select {
			case p := <-reply:
				return p, nil
			case <-ctx.Done(): // как desktop.PickFolder: обрыв закрывает окно, поток завершается
				return "", nil
			}
		}})
	for _, a := range []Actor{{Kind: KindAdmin, Session: "aaaabbbb"}, {Kind: KindAdmin}} {
		if p, err := ctl.BrowseFolder(context.Background(), a, `C:\`); !errors.Is(err, ErrLocalOnly) || p != "" {
			t.Fatalf("remote %+v: %q, %v", a, p, err)
		}
	}
	if len(calls) != 0 {
		t.Fatal("dialog opened for a remote session")
	}
	// Путь.
	type result struct {
		path string
		err  error
	}
	first := make(chan result, 1)
	go func() {
		p, err := ctl.BrowseFolder(context.Background(), local, `C:\`)
		first <- result{p, err}
	}()
	var c call
	select {
	case c = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("dialog not opened")
	}
	if c.start != `C:\` {
		t.Fatalf("start %q", c.start)
	}
	// Второй запрос при открытом диалоге — сразу ErrDialogOpen, диалог не вызывается.
	if p, err := ctl.BrowseFolder(context.Background(), local, ""); !errors.Is(err, ErrDialogOpen) || p != "" {
		t.Fatalf("second: %q, %v", p, err)
	}
	if ErrDialogOpen.Error() != "a folder dialog is already open on the PC" {
		t.Fatalf("text %q", ErrDialogOpen.Error())
	}
	reply <- `C:\Strata-Q4`
	if r := <-first; r.err != nil || r.path != `C:\Strata-Q4` {
		t.Fatalf("picked: %+v", r)
	}
	// Отмена — пустой путь без ошибки; диалог снова доступен.
	reply <- ""
	if p, err := ctl.BrowseFolder(context.Background(), local, ""); err != nil || p != "" {
		t.Fatalf("cancelled: %q, %v", p, err)
	}
	<-calls
	// Обрыв запроса: контекст отменён — результат отбрасывается, следующий диалог открывается.
	ctx, cancel := context.WithCancel(context.Background())
	aborted := make(chan result, 1)
	go func() {
		p, err := ctl.BrowseFolder(ctx, local, "")
		aborted <- result{p, err}
	}()
	c = <-calls
	cancel()
	reply <- `C:\late` // поздний выбор после обрыва не возвращается
	r := <-aborted
	if !errors.Is(r.err, context.Canceled) || r.path != "" {
		t.Fatalf("aborted: %+v", r)
	}
	if c.ctx.Err() == nil {
		t.Fatal("dialog context is not the request context")
	}
	select { // выбор, который диалог мог не прочитать
	case <-reply:
	default:
	}
	reply <- `D:\Models`
	if p, err := ctl.BrowseFolder(context.Background(), local, ""); err != nil || p != `D:\Models` {
		t.Fatalf("after abort: %q, %v", p, err)
	}
	<-calls
	logMu.Lock()
	text := logBuf.String()
	logMu.Unlock()
	for _, want := range []string{`msg="folder dialog" actor=admin_api result=picked`, `msg="folder dialog" actor=admin_api result=cancelled`} {
		if !strings.Contains(text, want) {
			t.Fatalf("log has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Strata-Q4") || strings.Contains(text, "Models") {
		t.Fatalf("log reveals the path:\n%s", text)
	}
	// Без функции диалога — ошибка, не паника.
	if _, err := New(Options{Live: config.NewLive(&config.Config{})}).BrowseFolder(context.Background(), local, ""); err == nil {
		t.Fatal("no picker: no error")
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
