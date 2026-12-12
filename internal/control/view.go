package control

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/runtime"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
	"github.com/strigov/strigov-locallm/internal/scheduler"
)

// StateView — данные GET /api/admin/state (§9.5) без форматирования.
type StateView struct {
	Snap        *scheduler.Snapshot
	Cfg         *config.Config
	PauseSaved  bool
	AppliedETag string // "" — режим legacy
	DiskETag    string // "" — режим legacy или файл не читается
	OutOfSync   bool
}

// diskStamp — ETag файла при известных пути, размере и времени записи.
type diskStamp struct {
	path  string
	size  int64
	mtime time.Time
	etag  string
}

// State — Snapshot, применённый конфиг, pause_saved и сверка ETag применённого файла с файлом на диске.
func (c *Controller) State() StateView {
	cfg := c.live.Load()
	v := StateView{Snap: c.sched.Snapshot(), Cfg: cfg, PauseSaved: c.pauseSaved.Load()}
	if cfg.ModelsMode == config.ModeFile {
		v.AppliedETag = cfg.ModelsETag
		v.DiskETag = c.diskETag(cfg.ModelsFile)
		v.OutOfSync = v.DiskETag != v.AppliedETag
	}
	return v
}

// diskETag — ETag файла на диске; пересчитывается, только если размер или время записи изменились. Нет файла —
// "absent"; не читается — "".
func (c *Controller) diskETag(path string) string {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config.ETag(nil, false)
	}
	if err != nil {
		return ""
	}
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if d := c.disk; d.path == path && d.size == st.Size() && d.mtime.Equal(st.ModTime()) {
		return d.etag
	}
	_, etag, exists, err := config.ReadModelsFile(path)
	if err != nil {
		return ""
	}
	if !exists {
		return config.ETag(nil, false)
	}
	c.disk = diskStamp{path: path, size: st.Size(), mtime: st.ModTime(), etag: etag}
	return etag
}

// ModelsView — данные GET /api/admin/models (§9.5 v2, §10.2 v3). Срезы не nil.
type ModelsView struct {
	Mode, ModelsFile        string
	ModelsDirs, DefaultArgs []string
	BuiltinDefaultArgs      []string // встроенные аргументы llama-server (§5.2) для версии 2 при default_args == nil
	DefaultModel            string
	ETag                    string // ETag файла на диске; "" — legacy или файл не читается
	OutOfSync               bool
	DiskErrors              []config.FieldError
	Models                  []ModelView
	Version                 int           // версия показанного документа: 1 или 2
	Local                   bool          // может ли сессия менять рантаймы (§10.2); ставит шлюз по Actor
	Runtimes                []RuntimeView // рантаймы показанного документа (у версии 1 — неявный llama, если есть)
}

// RuntimeView — рантайм для GET /api/admin/models (§10.2): значения — как в документе (до раскрытия %VAR%);
// Available и Problem — на момент запроса, Stale — отличие от доступности в применённом каталоге.
type RuntimeView struct {
	ID, Kind, Dir, Exe string
	ModelsDirs         []string
	DefaultArgs        *[]string // nil — ключа нет
	Implicit           bool
	Available, Stale   bool
	Problem, Version   string
	Models             []string // модели документа, привязанные к рантайму, в порядке документа
}

// HideRevealed — вид для сессии не с ПК (Q23, R24): раскрытые значения %VAR% из llama.server_exe (rv), которые v2
// удалённой сессии не показывал, не попадают ни в одно поле. Рантайм llama с раскрытой записью — неявный версии 1 или
// записанный переходом на версию 2 — показывается как записан в llama.server_exe; тексты (problem рантаймов и
// вариантов, предупреждения, ошибки файла) — без раскрытых значений. ok == false — раскрытых значений нет.
func (v *ModelsView) HideRevealed(rv config.Revealed, ok bool) {
	if !ok {
		return
	}
	for i := range v.Runtimes {
		r := &v.Runtimes[i]
		if rv.Matches(r.Kind, r.Dir, r.Exe) {
			r.Dir, r.Exe = rv.SrcDir, rv.SrcExe
		}
		r.Problem = rv.Scrub(r.Problem)
	}
	scrubFields(rv, v.DiskErrors)
	for i := range v.Models {
		m := &v.Models[i]
		scrubFields(rv, m.Warnings)
		for j := range m.Variants {
			m.Variants[j].Problem = rv.Scrub(m.Variants[j].Problem)
		}
	}
}

// HideRevealed — поиск для сессии не с ПК (Q23): тексты ошибок без раскрытых значений %VAR% из llama.server_exe.
func (v *ScanView) HideRevealed(rv config.Revealed, ok bool) {
	if !ok {
		return
	}
	scrub := func(es []gguf.ScanError) {
		for i := range es {
			es[i].Message = rv.Scrub(es[i].Message)
		}
	}
	scrub(v.Errors)
	for i := range v.Runtimes {
		scrub(v.Runtimes[i].Errors)
	}
}

func scrubFields(rv config.Revealed, fs []config.FieldError) {
	for i := range fs {
		fs[i].Message = rv.Scrub(fs[i].Message)
	}
}

// ModelView — модель документа; строки — до раскрытия %VAR%. Срезы не nil.
type ModelView struct {
	ID, Path        string
	Runtime         string // имя рантайма; у версии 1 — llama, если есть неявный рантайм, иначе ""
	Kind            string // вид рантайма модели; "" — рантайма нет
	PathHandOnly    bool
	Args            []string
	ArgsHandOnly    bool
	Profiles        []ProfileView
	Variants        []VariantView // варианты запроса (§10.2)
	HandOnlyReasons []string
	Info            *gguf.Info  // nil — заголовок не прочитан
	StrataInfo      *StrataInfo // сведения run-конфига модели Strata доступного рантайма (§10.2); nil — нет
	Warnings        []config.FieldError
}

// StrataInfo — info модели Strata (§10.2): имя модели Strata из run-конфига, контекст и картинки каталога.
type StrataInfo struct {
	ModelName string
	Context   int
	Vision    bool
}

// VariantView — вариант модели: имя и файл списка как в документе (до раскрытия %VAR%), число пар прочитанного
// списка (nil — список не читался: рантайм модели недоступен при сборке, §8.2) и причина.
type VariantView struct {
	Name, LogitBiasFile string
	Entries             *int
	HandOnly            bool
	Problem             string
}

// ProfileView — профиль модели. Args не nil.
type ProfileView struct {
	Name     string
	Args     []string
	HandOnly bool
}

// Revealed — раскрытые значения %VAR% из llama.server_exe применённого конфига (Q23): что HideRevealed скрывает от
// сессии не с ПК.
func (c *Controller) Revealed() (config.Revealed, bool) {
	return config.RevealedImplicit(c.live.Load())
}

// Models — документ файла на диске, если он проходит проверку старта (WithModelsFile), иначе применённый документ
// и ошибки файла в DiskErrors (тексты без значений). Метки hand_only — по правилам панели; info — из кэша GGUF или из
// run-конфига Strata; warnings — §8.4 и предупреждения Strata каталога (ПР8). Ожидание заголовков ограничено ctx и
// warnTimeout. Доступность рантаймов проверяется на момент вызова (§5.2).
func (c *Controller) Models(ctx context.Context) ModelsView {
	cfg := c.live.Load()
	v := ModelsView{Mode: cfg.ModelsMode, ModelsFile: cfg.ModelsFile, ModelsDirs: orEmpty(cfg.ModelsDirs),
		DefaultArgs: orEmpty(cfg.Llama.DefaultArgsSource), BuiltinDefaultArgs: config.BuiltinDefaultArgs(),
		DefaultModel: cfg.Swap.DefaultModel, DiskErrors: []config.FieldError{}, Models: []ModelView{}}
	show := cfg
	if cfg.ModelsMode == config.ModeFile {
		data, etag, exists, err := config.ReadModelsFile(cfg.ModelsFile)
		if err != nil {
			v.DiskErrors = append(v.DiskErrors, config.FieldError{Field: "models_file", Message: "cannot read the file"})
		} else {
			v.ETag = etag
			if disk, errs := cfg.WithModelsFile(data, exists); errs != nil {
				v.DiskErrors = errs
			} else {
				show = disk
			}
		}
		v.OutOfSync = v.ETag != cfg.ModelsETag
	}
	doc := show.ModelsDoc
	if doc == nil {
		doc = &config.ModelsDoc{}
	}
	v.Version = show.DocVersion
	marks := config.HandOnlyMarks(show, doc)
	applied := appliedVariants(cfg)
	wctx, cancel := context.WithTimeout(ctx, c.warnTimeout)
	defer cancel()
	checked := c.checkModels(wctx, show)
	v.Runtimes = runtimeViews(cfg, show, doc)
	for i, m := range doc.Models {
		rt := binding(doc, m)
		r, _ := show.Runtime(rt)
		mv := ModelView{ID: m.ID, Path: m.Path, Runtime: rt, Kind: r.Kind, PathHandOnly: marks[i].Path, Args: orEmpty(m.Args),
			ArgsHandOnly: marks[i].Args, Profiles: []ProfileView{}, Variants: []VariantView{},
			HandOnlyReasons: orEmpty(marks[i].Reasons), Warnings: checked[i].warnings, Info: checked[i].info}
		group := checked[i].group
		for j, dv := range m.Variants {
			vv := VariantView{Name: dv.Name, LogitBiasFile: dv.LogitBiasFile}
			if j < len(marks[i].Variants) {
				vv.HandOnly = marks[i].Variants[j]
			}
			// entries и problem — из применённого каталога (live): до «Применить файл» вернувшаяся папка или
			// заменённый список ничего не меняют (§5.2); текущая доступность — в runtimes (available, stale).
			// Только если применённая запись — та же строка документа: тот же рантайм и тот же файл списка; иначе
			// (файл или рантайм сменены в models.yaml) число записей неизвестно до применения.
			var shown string
			if len(group) > 0 && j < len(group[0].Variants) {
				shown = group[0].Variants[j].BiasFile
			}
			if av, ok := applied[[2]string{m.ID, dv.Name}]; ok && av.rt.ID == rt && shown != "" &&
				sameFile(av.v.BiasFile, shown) {
				if av.v.Bias != nil {
					n := av.v.Entries
					vv.Entries = &n
				} else if !av.rt.Available && av.rt.Kind != "" {
					vv.Problem = fmt.Sprintf("runtime %q was not available when the models were applied", av.rt.ID)
				}
			}
			mv.Variants = append(mv.Variants, vv)
		}
		for j, p := range m.Profiles {
			mv.Profiles = append(mv.Profiles, ProfileView{Name: p.Name, Args: orEmpty(p.Args), HandOnly: marks[i].Profiles[j]})
		}
		if len(group) > 0 {
			base := group[0]
			if base.RT.Kind == config.KindStrata && base.RT.Available {
				if rc, err := kinds.ReadRunConfig(base.Path); err == nil {
					mv.StrataInfo = &StrataInfo{ModelName: rc.ModelName, Context: base.ContextLength, Vision: base.Vision}
				}
				mv.Warnings = append(mv.Warnings, strataWarnings(show, i, group)...)
			}
		}
		v.Models = append(v.Models, mv)
	}
	return v
}

// sameFile — один и тот же файл: канонические пути с регистром с диска, как config.RootsKey (Q20). В папке с учётом
// регистра ru.json и RU.json — разные файлы; в обычной Canonical сводит написания к одному.
func sameFile(a, b string) bool {
	return a == b || config.RootsKey([]string{a}) == config.RootsKey([]string{b})
}

// appliedVariant — вариант базового имени запуска применённого каталога и рантайм этого имени.
type appliedVariant struct {
	v  config.Variant
	rt config.RuntimeSpec
}

// appliedVariants — варианты применённого каталога по (id модели, имя варианта).
func appliedVariants(cfg *config.Config) map[[2]string]appliedVariant {
	out := map[[2]string]appliedVariant{}
	for _, m := range cfg.Models {
		if m.Profile != "" {
			continue
		}
		for _, v := range m.Variants {
			out[[2]string{m.ID, v.Name}] = appliedVariant{v, m.RT}
		}
	}
	return out
}

// binding — рантайм модели документа: поле runtime, у формы версии 1 — неявный рантайм (если есть).
func binding(doc *config.ModelsDoc, m config.DocModel) string {
	if m.Runtime == "" && doc.Implicit != nil {
		return doc.Implicit.ID
	}
	return m.Runtime
}

// strataWarnings — предупреждения каталога (ПР8) имён запуска модели документа i: у базового имени — поле args,
// у профиля — его args; предупреждение профиля, уже названное у базового имени, не повторяется.
func strataWarnings(show *config.Config, i int, group []config.Model) []config.FieldError {
	var out []config.FieldError
	base := show.ModelWarnings[group[0].ID]
	for _, w := range base {
		out = append(out, config.FieldError{Field: fmt.Sprintf("models[%d].args", i), Message: w})
	}
	for j, m := range group[1:] {
		for _, w := range show.ModelWarnings[m.ID] {
			if !slices.Contains(base, w) {
				out = append(out, config.FieldError{Field: fmt.Sprintf("models[%d].profiles[%d].args", i, j), Message: w})
			}
		}
	}
	return out
}

// runtimeViews — рантаймы показанного документа (§10.2): значения документа (у версии 1 — запись неявного рантайма),
// доступность сейчас (kinds.Check по каноническому пути), stale — отличие от доступности применённого каталога live.
func runtimeViews(live, show *config.Config, doc *config.ModelsDoc) []RuntimeView {
	drs := doc.Runtimes
	if len(drs) == 0 && doc.Implicit != nil {
		drs = []config.DocRuntime{*doc.Implicit}
	}
	out := make([]RuntimeView, 0, len(drs))
	for _, dr := range drs {
		r, _ := show.Runtime(dr.ID)
		rv := RuntimeView{ID: dr.ID, Kind: dr.Kind, Dir: dr.Dir, Exe: dr.Exe, ModelsDirs: slices.Clone(dr.ModelsDirs),
			Implicit: r.Implicit, Available: r.Available, Problem: r.Problem, Models: []string{}}
		if len(rv.ModelsDirs) == 0 && dr.Kind == config.KindStrata && dr.Dir != "" {
			rv.ModelsDirs = []string{dr.Dir} // §5.3: по умолчанию — папка рантайма
		}
		rv.ModelsDirs = orEmpty(rv.ModelsDirs)
		if dr.DefaultArgs != nil {
			d := slices.Clone(*dr.DefaultArgs)
			if d == nil {
				d = []string{}
			}
			rv.DefaultArgs = &d
		}
		if r.Dir != "" {
			rv.Available, rv.Problem = kinds.Check(r.Kind, r.Dir, r.Exe, config.Canonical)
		}
		if rv.Available && r.Kind == config.KindStrata {
			rv.Version = runtime.Detect(r.Dir).Version
		}
		if a, ok := live.Runtime(dr.ID); ok {
			rv.Stale = a.Available != rv.Available
		}
		for _, m := range doc.Models {
			if binding(doc, m) == dr.ID {
				rv.Models = append(rv.Models, m.ID)
			}
		}
		out = append(out, rv)
	}
	return out
}

// ScanFile — файл поиска с именами моделей каталога, которые его используют. MMProj и UsedBy не nil.
type ScanFile struct {
	gguf.ScanModel
	UsedBy []string
}

// ScanConfig — найденный run-конфиг Strata (§9) с именами моделей каталога, которые его используют. UsedBy не nil.
type ScanConfig struct {
	runtime.ScanRunConfig
	UsedBy []string
}

// ScanGroup — результат поиска по одному рантайму (§9). Срезы не nil.
type ScanGroup struct {
	ID, Kind  string
	Roots     []string
	Files     []ScanFile   // llama: файлы .gguf
	Configs   []ScanConfig // strata: run-конфиги
	Errors    []gguf.ScanError
	Truncated bool
}

// ScanView — данные GET /api/admin/scan (§9.5 v2, §9 v3): прежние поля — объединение по рантаймам, Runtimes — группы.
// Срезы не nil.
type ScanView struct {
	Roots     []string
	Truncated bool
	Elapsed   time.Duration
	Files     []ScanFile
	Errors    []gguf.ScanError
	Runtimes  []ScanGroup
}

// scanWait — сколько обработчик ждёт весь поиск, вместе с used_by: срок обхода плюс запас (FR1-N1 ledger
// планировщика, критерий 3). Обход, застрявший в системном вызове, этим не прерывается; следующие вызовы
// присоединяются к нему и тоже ждут не дольше scanWait. Так же устроен расчёт used_by (usedByWait).
var scanWait = gguf.DefaultLimits.Timeout + 5*time.Second

// canonical — config.Canonical для used_by; точка подмены (тесты пакета).
var canonical = config.Canonical

// runtimeCheck — проверка папки рантайма при поиске (kinds.Check); точка подмены тестов (зависший сетевой путь).
var runtimeCheck = kinds.Check

type runtimeCheckCall struct {
	done    chan struct{}
	ok      bool
	problem string
}

// checkWithin — ждёт проверки рантайма до отмены ctx. kinds.Check может зависнуть на сетевом пути.
// Повторный поиск присоединяется к идущей проверке той же программы. Готовые результаты не кэшируются.
func (c *Controller) checkWithin(ctx context.Context, rt config.Runtime) (ok bool, problem string, checked bool) {
	if ctx.Err() != nil {
		return false, "", false
	}
	key := [3]string{rt.Kind, rt.Dir, rt.Exe}
	c.checkMu.Lock()
	call := c.checks[key]
	if call == nil {
		call = &runtimeCheckCall{done: make(chan struct{})}
		c.checks[key] = call
		check := runtimeCheck // проверка может пережить возврат по ctx и восстановление шва (Q21)
		go func() {
			call.ok, call.problem = check(rt.Kind, rt.Dir, rt.Exe, config.Canonical)
			c.checkMu.Lock()
			delete(c.checks, key)
			c.checkMu.Unlock()
			close(call.done)
		}()
	}
	c.checkMu.Unlock()
	select {
	case <-call.done:
		return call.ok, call.problem, true
	case <-ctx.Done():
		return false, "", false
	}
}

// errScanTimeout — текст ошибки поиска, не уложившегося в scanWait.
const errScanTimeout = "scan did not finish in time"

// Scan — поиск по папкам моделей всех рантаймов каталога (§9): llama — .gguf (§8.2 v2), strata — run-конфиги.
// Рантайм, недоступный сейчас, пропускается и назван в errors. Не дождались обхода — truncated и ошибка
// "scan did not finish in time" без файлов; не дождались used_by — файлы с пустыми used_by, truncated и та же
// ошибка. Весь вызов — не дольше scanWait.
func (c *Controller) Scan(ctx context.Context) ScanView {
	cfg := c.live.Load()
	return c.scanRuntimes(ctx, cfg, cfg.Runtimes)
}

// ScanRuntime — Scan по папкам моделей одного рантайма каталога; false — рантайма с таким именем нет.
func (c *Controller) ScanRuntime(ctx context.Context, id string) (ScanView, bool) {
	cfg := c.live.Load()
	rt, ok := cfg.Runtime(id)
	if !ok {
		return ScanView{}, false
	}
	return c.scanRuntimes(ctx, cfg, []config.Runtime{rt}), true
}

// scanRuntimes — поиск по рантаймам rts каталога cfg. Обход идёт только внутри rt.ModelsDirs (канонические корни
// каталога): поиск по рантайму не выходит за его папки моделей.
func (c *Controller) scanRuntimes(ctx context.Context, cfg *config.Config, rts []config.Runtime) ScanView {
	v := ScanView{Roots: []string{}, Files: []ScanFile{}, Errors: []gguf.ScanError{}, Runtimes: []ScanGroup{}}
	start := c.now()
	wctx, cancel := context.WithTimeout(ctx, scanWait)
	defer cancel()
	timedOut, found := false, false
	var models [][]gguf.ScanModel // по группам: результаты .gguf
	var configs [][]runtime.ScanRunConfig
	for _, rt := range rts {
		g := ScanGroup{ID: rt.ID, Kind: rt.Kind, Roots: []string{}, Files: []ScanFile{}, Configs: []ScanConfig{}, Errors: []gguf.ScanError{}}
		var gm []gguf.ScanModel
		var gc []runtime.ScanRunConfig
		ok, problem, checked := false, rt.Problem, true
		switch {
		case rt.Dir == "":
		case timedOut:
			checked = false
		default:
			if ok, problem, checked = c.checkWithin(wctx, rt); !checked {
				timedOut = true
			}
		}
		switch {
		case !checked: // проверка папки не уложилась в срок (сетевой путь): ошибка срока — одна на весь ответ
			g.Truncated = true
		case !ok:
			e := gguf.ScanError{Message: fmt.Sprintf("runtime %q is not available: %s", rt.ID, problem)}
			g.Errors = append(g.Errors, e)
			v.Errors = append(v.Errors, e)
		case len(rt.ModelsDirs) == 0:
		case timedOut:
			g.Truncated = true
		default:
			v.Roots = append(v.Roots, rt.ModelsDirs...)
			g.Roots = slices.Clone(rt.ModelsDirs)
			var err error
			if rt.Kind == config.KindStrata {
				var res runtime.ScanResult
				res, err = c.runScanner.Scan(wctx, rt.ModelsDirs)
				gc = res.Files
				g.Truncated = res.Truncated
				for _, e := range res.Errors {
					g.Errors = append(g.Errors, gguf.ScanError{Path: e.Path, Message: e.Message})
				}
			} else if c.scanner != nil {
				var res gguf.ScanResult
				res, err = c.scanner.Scan(wctx, rt.ModelsDirs)
				gm = res.Models
				g.Truncated = res.Truncated
				g.Errors = append(g.Errors, res.Errors...)
			}
			if err != nil {
				timedOut, g.Truncated = true, true
				gm, gc = nil, nil
			}
			found = found || len(gm) > 0 || len(gc) > 0
			v.Errors = append(v.Errors, g.Errors...)
		}
		v.Truncated = v.Truncated || g.Truncated
		models, configs = append(models, gm), append(configs, gc)
		v.Runtimes = append(v.Runtimes, g)
	}
	if timedOut {
		v.Errors = append(v.Errors, gguf.ScanError{Message: errScanTimeout})
	}
	var used map[string][]string
	if found && !timedOut {
		var ok bool
		used, ok = c.usedByWait(wctx, cfg) // тот же срок: Canonical путей каталога может висеть на сетевом пути
		if !ok {
			v.Truncated = true
			v.Errors = append(v.Errors, gguf.ScanError{Message: errScanTimeout})
		}
	}
	usedOf := func(p string) []string {
		if ids := used[filepath.Clean(p)]; ids != nil {
			return ids
		}
		return []string{}
	}
	for k := range v.Runtimes {
		g := &v.Runtimes[k]
		for _, m := range models[k] {
			f := ScanFile{ScanModel: m, UsedBy: usedOf(m.Path)}
			f.MMProj = orEmpty(slices.Clone(m.MMProj)) // срезы результата общие: копия
			g.Files = append(g.Files, f)
			v.Files = append(v.Files, f)
		}
		for _, rc := range configs[k] {
			g.Configs = append(g.Configs, ScanConfig{ScanRunConfig: rc, UsedBy: usedOf(rc.Path)})
		}
	}
	v.Elapsed = c.now().Sub(start)
	return v
}

// usedByWait — usedBy(cfg) с ожиданием, ограниченным ctx. Canonical не принимает ctx и на недоступном сетевом пути
// модели, добавленной вручную, висит в системном вызове, поэтому расчёт идёт в отдельной горутине. usedSem пускает
// не больше одного расчёта сразу: зависший расчёт не плодит новых, следующие вызовы ждут его в пределах своего срока.
// false — не дождались.
func (c *Controller) usedByWait(ctx context.Context, cfg *config.Config) (map[string][]string, bool) {
	select {
	case c.usedSem <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	ch := make(chan map[string][]string, 1)
	go func() {
		defer func() { <-c.usedSem }()
		ch <- usedBy(cfg)
	}()
	select {
	case m := <-ch:
		return m, true
	case <-ctx.Done():
		return nil, false
	}
}

// usedBy — канонический путь → базовые имена моделей, которые используют файл как модель или как значение
// --mmproj (порядок каталога, без повторов). Пути поиска уже канонические: корни models_dirs канонические,
// а ссылки внутри корней не обходятся. Canonical возвращает регистр с диска, как и в config.RootsKey.
func usedBy(cfg *config.Config) map[string][]string {
	out := map[string][]string{}
	canon := map[string]string{}
	add := func(p, id string) {
		k, ok := canon[p]
		if !ok {
			cp, err := canonical(p)
			if err == nil {
				k = filepath.Clean(cp)
			}
			canon[p] = k
		}
		if k != "" && !slices.Contains(out[k], id) {
			out[k] = append(out[k], id)
		}
	}
	for _, m := range cfg.Models {
		add(m.Path, m.Base)
		for _, k := range mmprojValues(m.Args) {
			add(m.Args[k], m.Base)
		}
	}
	return out
}

// orEmpty — s или пустой срез вместо nil (в JSON — [], а не null).
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
