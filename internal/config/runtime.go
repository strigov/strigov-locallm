package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// Виды рантаймов (§5.1 спецификации v3).
const (
	KindLlama  = kinds.KindLlama
	KindStrata = kinds.KindStrata
)

// ImplicitRuntimeID — имя неявного рантайма llama (§5.4) и рантайма, под которым он пишется при переходе на версию 2.
const ImplicitRuntimeID = "llama"

// Пределы раздела runtimes (§5.1).
const (
	maxRuntimes          = 16
	maxRuntimeModelsDirs = 16
)

var runtimeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// Runtime — зарегистрированный рантайм каталога (§4.3).
type Runtime struct {
	ID          string
	Kind        string   // "llama" или "strata"
	Dir         string   // канонический путь папки рантайма
	Exe         string   // llama: имя файла в Dir (по умолчанию kinds.LlamaExe); strata: ""
	ModelsDirs  []string // канонические корни; недоступные пропущены
	DefaultArgs []string // только llama; после раскрытия %VAR%
	Implicit    bool     // собран из locallm.yaml (§5.4)
	Argv0       string   // llama: argv[0] (§5.4)
	Available   bool     // доступность при сборке каталога (§5.2)
	Problem     string   // причина недоступности
}

// RuntimeSpec — неизменяемое описание рантайма имени запуска на момент сборки каталога (§4.4). Копируется в каждое имя
// запуска; срезы после сборки не изменяются.
type RuntimeSpec struct {
	ID          string
	Kind        string   // "llama" или "strata"
	Dir         string   // канонический путь папки рантайма
	Exe         string   // llama: имя файла в Dir; strata: ""
	Argv0       string   // llama: argv[0] (§5.4): у неявного — раскрытый llama.server_exe как есть, иначе dir из файла + Exe
	DefaultArgs []string // только llama; после раскрытия %VAR%
	Available   bool     // доступность при сборке каталога (§5.2)
	Problem     string   // причина недоступности; без значений путей вне Dir
}

// Отказ до запуска (ПР11, H36): причина и код выхода отказа Refusal — одно представление для супервизора
// (LoadError) и POST /models/load (scheduler.RuntimeUnavailable).
const (
	RefusalReason   = "runtime_unavailable"
	RefusalExitCode = -1
)

// Refusal — текст отказа runtime_unavailable (ПР11, §5.2, §8.3): рантайм был недоступен при сборке каталога. Если
// программа уже вернулась — текст D8 («apply the models file again»), иначе причина проверки. refused == false — запуск
// разрешён (рантайм был доступен или описание нулевое). Общий для супервизора и POST /models/load (H36).
func (r RuntimeSpec) Refusal() (msg string, refused bool) {
	if r.Kind == "" || r.Available {
		return "", false
	}
	if ok, problem := kinds.Check(r.Kind, r.Dir, r.Exe, Canonical); !ok {
		return fmt.Sprintf("runtime %q is not available: %s", r.ID, problem), true
	}
	return fmt.Sprintf("runtime %q was not available when the models were applied; apply the models file again", r.ID), true
}

// spec — свежая копия описания рантайма для одного имени запуска (K13: срезы не общие).
func (r *Runtime) spec() RuntimeSpec {
	return RuntimeSpec{ID: r.ID, Kind: r.Kind, Dir: r.Dir, Exe: r.Exe, Argv0: r.Argv0,
		DefaultArgs: slices.Clone(r.DefaultArgs), Available: r.Available, Problem: r.Problem}
}

// LlamaRuntimeSpec — описание неявного рантайма llama (§5.4) из пути программы и default_args: Argv0 = exe ровно как
// передан, Dir — канонический путь его папки (UNC — filepath.Clean, без обращения к сети), Exe — имя файла.
func LlamaRuntimeSpec(exe string, defaultArgs []string) RuntimeSpec {
	return RuntimeSpec{ID: ImplicitRuntimeID, Kind: KindLlama, Dir: canonicalFolder(parentPath(exe)),
		Exe: filepath.Base(exe), Argv0: exe, DefaultArgs: slices.Clone(defaultArgs), Available: true}
}

// isUNC — путь начинается с \\ (UNC или префикс \\?\, \\.\).
func isUNC(p string) bool {
	q := strings.ReplaceAll(p, "/", `\`)
	return strings.HasPrefix(q, `\\`)
}

// canonicalFolder — канонический путь папки: Canonical для локального пути, filepath.Clean для UNC и для папки,
// которую не удалось открыть.
func canonicalFolder(dir string) string {
	if isUNC(dir) {
		return filepath.Clean(dir)
	}
	if c, err := canonicalPath(dir); err == nil {
		return c
	}
	return filepath.Clean(dir)
}

// Runtime — рантайм каталога по имени.
func (c *Config) Runtime(id string) (Runtime, bool) {
	for _, r := range c.Runtimes {
		if r.ID == id {
			return r, true
		}
	}
	return Runtime{}, false
}

// ReadsGGUF — читаются ли заголовки GGUF модели (ПР8): нулевой RT (литералы тестов) — да, как в v2; llama — только
// у доступного рантайма; strata — никогда.
func ReadsGGUF(m Model) bool {
	switch m.RT.Kind {
	case "":
		return true
	case KindLlama:
		return m.RT.Available
	}
	return false
}

// implicitRuntime — неявный рантайм llama (§5.4) из llama.server_exe, llama.default_args и общего models_dirs, и его
// запись в документе версии 1 (сырые значения для перехода на версию 2). Вызывающий проверяет, что server_exe задан.
func implicitRuntime(c *Config) (*Runtime, *DocRuntime) {
	rt := &Runtime{ID: ImplicitRuntimeID, Kind: KindLlama, Dir: canonicalFolder(parentPath(c.Llama.ServerExe)),
		Exe: filepath.Base(c.Llama.ServerExe), ModelsDirs: slices.Clone(c.ModelsDirs),
		DefaultArgs: slices.Clone(c.Llama.DefaultArgs), Implicit: true, Argv0: c.Llama.ServerExe, Available: true}
	src := c.Llama.ServerExeSource
	if src == "" {
		src = c.Llama.ServerExe
	}
	def := slices.Clone(c.Llama.DefaultArgsSource)
	if def == nil {
		def = []string{}
	}
	dir, exe := implicitDirExe(src, c.Llama.ServerExe)
	doc := &DocRuntime{ID: ImplicitRuntimeID, Kind: KindLlama, Dir: dir, Exe: exe,
		ModelsDirs: slices.Clone(c.ModelsDirsSource), DefaultArgs: &def}
	return rt, doc
}

// Revealed — раскрытые значения %VAR% из llama.server_exe (Q23, R24): Dir и Exe — запись рантайма llama, как её пишет
// переход на версию 2 (§5.4); SrcDir и SrcExe — как записано в llama.server_exe (без разделителя — SrcDir "" и SrcExe
// целиком). Удалённой сессии хост показывает вместо записи и в текстах значения как записано, как в v2.
type Revealed struct {
	Dir, Exe       string
	SrcDir, SrcExe string
	texts          [][2]string // замены в тексте: раскрытое значение → как записано; длинные раньше
}

// RevealedImplicit — раскрытые значения пути llama.server_exe конфига c; false — их нет (поле не задано или запись
// без %VAR% в той части, что попадает в запись рантайма). Конфиг llama.server_exe один и до, и после перехода на
// версию 2, поэтому маска действует и для рантайма llama, записанного переходом.
func RevealedImplicit(c *Config) (Revealed, bool) {
	if c == nil || c.Llama.ServerExe == "" {
		return Revealed{}, false
	}
	src := c.Llama.ServerExeSource
	if src == "" {
		src = c.Llama.ServerExe
	}
	r := Revealed{}
	r.Dir, r.Exe = implicitDirExe(src, c.Llama.ServerExe)
	r.SrcDir, r.SrcExe = splitLast(src)
	if r.SrcExe == "" {
		r.SrcDir, r.SrcExe = "", src
	}
	if r.Dir == r.SrcDir && r.Exe == r.SrcExe {
		return Revealed{}, false
	}
	add := func(from, to string) {
		if from != "" && !strings.EqualFold(from, to) {
			r.texts = append(r.texts, [2]string{from, to})
		}
	}
	add(c.Llama.ServerExe, src)
	if r.Dir != r.SrcDir {
		to := r.SrcDir
		if to == "" { // переменная — весь путь: папка — часть её значения
			to = src
		}
		dir := parentPath(c.Llama.ServerExe)
		add(dir, to)
		add(strings.ReplaceAll(dir, "%", "%%"), to)
	}
	add(r.Exe, r.SrcExe)
	return r, true
}

// Matches — запись рантайма (вид, папка, exe как в документе) — раскрытая запись llama.server_exe.
func (r Revealed) Matches(kind, dir, exe string) bool {
	if r.Exe == "" || kind != KindLlama {
		return false
	}
	if exe == "" {
		exe = kinds.LlamaExe
	}
	return pathEqual(exe, r.Exe) && canonFolderText(dir) == canonFolderText(r.Dir)
}

// Masked — запись — маска раскрытой записи (как её показывает удалённой сессии вид §10.2).
func (r Revealed) Masked(dir, exe string) bool {
	return r.Exe != "" && dir == r.SrcDir && exe == r.SrcExe
}

// Scrub — текст s без раскрытых значений: каждое (без учёта регистра) заменено записью как в llama.server_exe.
func (r Revealed) Scrub(s string) string {
	for _, t := range r.texts {
		s = replaceFold(s, t[0], t[1])
	}
	return s
}

// replaceFold — strings.ReplaceAll без учёта регистра (ASCII и Unicode простой свёртки по strings.EqualFold).
func replaceFold(s, old, repl string) string {
	if old == "" {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if i+len(old) <= len(s) && strings.EqualFold(s[i:i+len(old)], old) {
			b.WriteString(repl)
			i += len(old)
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// UnmaskRuntimes — шаг 5a удалённого PUT (R24): запись рантайма тела, равная маске раскрытой записи рантайма с тем
// же именем в опорном документе ref, заменяется записью опорного — маска не принимается за значение.
func UnmaskRuntimes(c *Config, ref, doc *ModelsDoc) {
	r, ok := RevealedImplicit(c)
	if !ok || doc == nil {
		return
	}
	for _, rr := range refRuntimes(ref) {
		if !r.Matches(rr.Kind, rr.Dir, rr.Exe) {
			continue
		}
		for i := range doc.Runtimes {
			if d := &doc.Runtimes[i]; d.ID == rr.ID && d.Kind == rr.Kind && r.Masked(d.Dir, d.Exe) {
				d.Dir, d.Exe = rr.Dir, rr.Exe
			}
		}
	}
}

// implicitDirExe — dir и exe записи неявного рантайма (§5.4, Q1): exe — имя файла раскрытого server_exe (exe в
// файле не раскрывается); dir — папка как записана, если после раскрытия и добавления exe
// получается исходный путь программы, иначе папка раскрытого пути (переменная содержит путь целиком или его часть с разделителем).
func implicitDirExe(src, expanded string) (string, string) {
	exe := filepath.Base(expanded)
	if dir, last := splitLast(src); last != "" {
		if d, err := expand(dir); err == nil && runtimeDirSyntax(d, true) &&
			pathEqual(filepath.Clean(runtimeProgram(d, exe)), filepath.Clean(expanded)) {
			return dir, exe
		}
	}
	// Раскрытая папка пишется в файл, где %VAR% снова раскрывается: буквальный % удваивается (Q1).
	return strings.ReplaceAll(parentPath(expanded), "%", "%%"), exe
}

// buildRuntime — рантайм документа версии 2 (§5.5 п. 16): имя, вид, папка, exe, папки моделей, default_args,
// доступность. Ошибки — FieldError с полем runtimes.<id>[.поле]; предупреждения — для журнала (config warning).
func buildRuntime(dr DocRuntime, style fieldStyle) (Runtime, []error, []string) {
	var errs []error
	var warns []string
	f := "runtimes." + dr.ID
	if !runtimeIDRe.MatchString(dr.ID) {
		errs = append(errs, FieldError{f, fmt.Sprintf("invalid runtime name (must match %s)", runtimeIDRe)})
	}
	rt := Runtime{ID: dr.ID, Kind: dr.Kind}
	switch dr.Kind {
	case KindLlama, KindStrata:
	case "":
		errs = append(errs, FieldError{f + ".kind", "required"})
	default:
		errs = append(errs, FieldError{f + ".kind", "must be llama or strata"})
	}
	if dr.Kind == KindStrata {
		if dr.Exe != "" {
			errs = append(errs, FieldError{f + ".exe", "only for kind llama"})
		}
		if dr.DefaultArgs != nil {
			errs = append(errs, FieldError{f + ".default_args", "only for kind llama"})
		}
	}
	if dr.Kind == KindLlama {
		rt.Exe = dr.Exe
		if rt.Exe == "" {
			rt.Exe = kinds.LlamaExe
		} else if strings.ContainsAny(rt.Exe, `\/:`) || rt.Exe == "." || rt.Exe == ".." || hasControlOrEmpty(rt.Exe) {
			errs = append(errs, FieldError{f + ".exe", "must be a file name in the runtime folder, without path separators"})
		}
	}
	dir := ""
	dirOK := false
	if dr.Dir == "" {
		errs = append(errs, FieldError{f + ".dir", "required"})
	} else {
		n := len(errs)
		dir = expandField(&errs, f+".dir", dr.Dir)
		if len(errs) == n {
			if !runtimeDirSyntax(dir, dr.Kind == KindLlama) {
				errs = append(errs, FieldError{f + ".dir", msgRuntimeDir})
			} else {
				dirOK = true
			}
		}
	}
	if dirOK && dr.Kind == KindStrata && networkVolume(dir) { // Q7: strata — не сетевой диск
		errs = append(errs, FieldError{f + ".dir", msgRuntimeDir})
		dirOK = false
	}
	if dirOK {
		rt.Dir = canonicalFolder(dir)
		if dr.Kind == KindStrata && networkVolume(rt.Dir) { // ссылка на сетевую папку
			errs = append(errs, FieldError{f + ".dir", msgRuntimeDir})
			dirOK, rt.Dir = false, ""
		}
	}
	if dirOK {
		if dr.Kind == KindLlama {
			rt.Argv0 = runtimeProgram(dir, rt.Exe)
		}
		if dr.Kind == KindLlama || dr.Kind == KindStrata {
			rt.Available, rt.Problem = kinds.Check(dr.Kind, dir, rt.Exe, canonicalPath)
			if !rt.Available {
				warns = append(warns, fmt.Sprintf("runtime %q is not available: %s", dr.ID, rt.Problem))
			}
		}
	}
	if len(dr.ModelsDirs) > maxRuntimeModelsDirs {
		errs = append(errs, FieldError{f + ".models_dirs", fmt.Sprintf("at most %d entries", maxRuntimeModelsDirs)})
	}
	if len(dr.ModelsDirs) == 0 {
		if dr.Kind == KindStrata && dirOK && rt.Available {
			rt.ModelsDirs = []string{rt.Dir}
		}
	} else {
		rt.ModelsDirs = runtimeModelsDirs(&errs, &warns, f+".models_dirs", dr.ModelsDirs, style.valueFree())
	}
	if dr.Kind == KindLlama {
		if dr.DefaultArgs == nil {
			rt.DefaultArgs = slices.Clone(defaultArgs)
		} else {
			checkListLimits(&errs, f+".default_args", *dr.DefaultArgs)
			rt.DefaultArgs = expandArgs(&errs, f+".default_args", *dr.DefaultArgs)
			checkArgsFiles(&errs, f+".default_args", rt.DefaultArgs, rt.Available || !dirOK)
		}
	}
	return rt, errs, warns
}

// runtimeDirSyntax — папка рантайма (§5.2): абсолютный путь без \\?\ и \\.\, без ':' после буквы диска; UNC — только
// у llama (исключение §5.2; из панели его ограничивает PV10).
func runtimeDirSyntax(p string, allowUNC bool) bool {
	if !plainAbsPath(p) {
		return false
	}
	if isUNC(p) {
		return allowUNC
	}
	return true
}

// runtimeModelsDirs — папки моделей рантайма (§5.3): правила models_dirs v2 §5.2 — абсолютный путь; существует, но не
// каталог — ошибка; не существует — предупреждение, папка пропускается. Возвращает канонические пути.
func runtimeModelsDirs(errs *[]error, warns *[]string, field string, dirs []string, valueFree bool) []string {
	var out []string
	for i, raw := range dirs {
		at := fmt.Sprintf("%s[%d]", field, i)
		n := len(*errs)
		d := expandField(errs, at, raw)
		if len(*errs) != n {
			continue
		}
		if !filepath.IsAbs(d) {
			msg := fmt.Sprintf("%q must be an absolute path", d)
			if valueFree {
				msg = "must be an absolute path"
			}
			*errs = append(*errs, FieldError{at, msg})
			continue
		}
		st, err := os.Stat(d)
		if err == nil && !st.IsDir() {
			msg := fmt.Sprintf("%q is not a directory", d)
			if valueFree {
				msg = "is not a directory"
			}
			*errs = append(*errs, FieldError{at, msg})
			continue
		}
		var canon string
		if err == nil {
			canon, err = canonicalPath(d)
		}
		if err != nil {
			*warns = append(*warns, fmt.Sprintf("%s: directory does not exist or is not available; skipped", at))
			continue
		}
		out = append(out, canon)
	}
	return out
}

// buildRuntimes — раздел runtimes документа версии 2: правила §5.5 п. 16 и пределы. Порядок документа сохраняется.
func buildRuntimes(rts []DocRuntime, style fieldStyle) ([]Runtime, []error, []string) {
	var errs []error
	var warns []string
	if len(rts) > maxRuntimes {
		errs = append(errs, FieldError{"runtimes", fmt.Sprintf("at most %d runtimes", maxRuntimes)})
	}
	seen := map[string]bool{}
	var out []Runtime
	for _, dr := range rts {
		if seen[dr.ID] {
			errs = append(errs, FieldError{"runtimes." + dr.ID, "duplicate runtime name"})
			continue
		}
		seen[dr.ID] = true
		rt, e, w := buildRuntime(dr, style)
		errs = append(errs, e...)
		warns = append(warns, w...)
		for _, prev := range out {
			if prev.Dir != "" && rt.Dir != "" && prev.Kind == rt.Kind && pathEqual(prev.Dir, rt.Dir) {
				errs = append(errs, FieldError{"runtimes." + dr.ID + ".dir", fmt.Sprintf("the same folder is already used by runtime %q", prev.ID)})
			}
		}
		out = append(out, rt)
	}
	return out, errs, warns
}

// RuntimeLog — строка журнала «runtime available» / «runtime unavailable» (§14) для main.
type RuntimeLog struct {
	Available bool
	Fields    []any
}

// RuntimeLogs — поля строк журнала §14 для рантаймов каталога: runtime, kind, dir, version, problem.
func (c *Config) RuntimeLogs() []RuntimeLog {
	out := make([]RuntimeLog, 0, len(c.Runtimes))
	for _, r := range c.Runtimes {
		version := ""
		if r.Kind == KindStrata && r.Available {
			version = kinds.Detect(r.Dir, canonicalPath).Version
		}
		out = append(out, RuntimeLog{Available: r.Available,
			Fields: []any{"runtime", r.ID, "kind", r.Kind, "dir", r.Dir, "version", version, "problem", r.Problem}})
	}
	return out
}

// splitLast — путь без последнего компонента, как записан, и последний компонент (§5.4: dir и exe неявного рантайма
// при переходе на версию 2). Корень тома сохраняет разделитель (C:\llama-server.exe → C:\).
func splitLast(p string) (string, string) {
	i := strings.LastIndexAny(p, pathSeparators)
	if i < 0 {
		return p, ""
	}
	dir := p[:i]
	if dir == "" || strings.HasSuffix(dir, ":") {
		dir = p[:i+1]
	}
	return dir, p[i+1:]
}

// canonRT — каноническая запись рантайма для сравнения PV9 (§5.6 v3): %VAR% раскрыты, папки — канонические пути
// с учётом правил платформы, значения по умолчанию подставлены; признак неявного рантайма не сравнивается.
type canonRT struct {
	id, kind, dir, exe string
	modelsDirs         []string
	defaultArgs        []string
}

// equal — совпадают ли канонические записи, кроме имени (R2: общее правило SameRuntimes и DiffRuntimes).
func (x canonRT) equal(y canonRT) bool {
	return x.kind == y.kind && x.dir == y.dir && x.exe == y.exe && slices.Equal(x.modelsDirs, y.modelsDirs) &&
		slices.Equal(x.defaultArgs, y.defaultArgs)
}

func canonFolderText(raw string) string {
	p, err := expand(raw)
	if err != nil {
		p = raw
	}
	if !filepath.IsAbs(p) {
		return pathKey(raw)
	}
	if !localVolume(p) { // сетевую или неизвестную папку сравнение не открывает (Q6): только текст
		return folderKey(filepath.Clean(p))
	}
	return folderKey(canonicalFolder(p))
}

// canonicalRecord — каноническая запись рантайма r. trusted == nil — все значения доверенные (опорный документ);
// иначе папки, которых нет в той же записи trusted (рантайм опорного с тем же именем), — новые значения из запроса: до
// открытия они проходят проверки текста PV6, PV4, PV7, а не прошедшие сравниваются как текст и с каноническими не
// совпадают (Q6).
func canonicalRecord(r DocRuntime, trusted *DocRuntime) canonRT {
	folder := func(raw string, known []string) string {
		if trusted != nil && !slices.Contains(known, raw) &&
			(hasControlOrEmpty(raw) || envRef(raw) || !plainAbsPath(strings.ReplaceAll(raw, "%%", "%"))) {
			return "\x00" + raw
		}
		return canonFolderText(raw)
	}
	var knownDir, knownDirs []string
	if trusted != nil {
		knownDir = []string{trusted.Dir}
		knownDirs = trusted.ModelsDirs
		if len(knownDirs) == 0 && trusted.Kind == KindStrata {
			knownDirs = knownDir
		}
	}
	c := canonRT{id: r.ID, kind: r.Kind, dir: folder(r.Dir, knownDir), exe: pathKey(r.Exe)}
	if r.Kind == KindLlama && c.exe == "" {
		c.exe = pathKey(kinds.LlamaExe)
	}
	dirs := r.ModelsDirs
	if len(dirs) == 0 && r.Kind == KindStrata {
		dirs = []string{r.Dir}
	}
	for _, d := range dirs {
		c.modelsDirs = append(c.modelsDirs, folder(d, knownDirs))
	}
	if r.Kind == KindLlama {
		def := defaultArgs
		if r.DefaultArgs != nil {
			def = *r.DefaultArgs
		}
		for _, a := range def {
			if v, err := expand(a); err == nil {
				a = v
			}
			c.defaultArgs = append(c.defaultArgs, a)
		}
	}
	return c
}

// SameRuntimes — совпадают ли разделы runtimes опорного документа ref и документа doc после приведения к канонической
// записи (PV9, §5.6 v3). Неявный рантайм версии 1 — как рантайм llama. Порядок записей учитывается.
func SameRuntimes(ref, doc *ModelsDoc) bool {
	a, b := refRuntimes(ref), refRuntimes(doc)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		trusted := &DocRuntime{} // у нового имени доверенных значений нет
		for _, r := range a {
			if r.ID == b[i].ID {
				trusted = &r
				break
			}
		}
		if x, y := canonicalRecord(a[i], nil), canonicalRecord(b[i], trusted); x.id != y.id || !x.equal(y) {
			return false
		}
	}
	return true
}

// CompleteV2Form — шаг 5a PUT (§10.3 v3, ПР5, ПР6): документ тела приводится к форме версии 2 по опорному документу ref.
// Без раздела runtimes (RuntimesSet == false) — раздел опорного (у версии 1 — неявный рантайм, если он есть, иначе
// пусто). Модель без runtime — рантайм модели с тем же id в опорном, иначе llama при неявном рантайме опорного,
// иначе ошибка models[i].runtime. После вызова doc.RuntimesSet == true.
func CompleteV2Form(ref, doc *ModelsDoc) []FieldError {
	if doc == nil {
		return nil
	}
	if ref == nil {
		ref = &ModelsDoc{}
	}
	if !doc.RuntimesSet {
		rts := refRuntimes(ref)
		doc.Runtimes = nil
		for _, r := range rts {
			doc.Runtimes = append(doc.Runtimes, r.clone())
		}
	}
	refBind := map[string]string{}
	for _, m := range ref.Models {
		if b := bindingOf(ref, m); b != "" && (v2Form(ref) || ref.Implicit != nil) {
			refBind[m.ID] = b
		}
	}
	var errs []FieldError
	for i := range doc.Models {
		m := &doc.Models[i]
		if m.Runtime != "" {
			continue
		}
		switch {
		case refBind[m.ID] != "":
			m.Runtime = refBind[m.ID]
		case ref.Implicit != nil && !v2Form(ref):
			m.Runtime = ImplicitRuntimeID
		default:
			errs = append(errs, FieldError{fmt.Sprintf("models[%d].runtime", i), "runtime is required"})
		}
	}
	doc.RuntimesSet = true
	return errs
}

// DiffRuntimes — имена рантаймов для строки журнала «runtimes changed» (§14 v3): новые (в порядке doc), удалённые
// (в порядке ref) и изменённые (каноническая запись другая; в порядке doc).
func DiffRuntimes(ref, doc *ModelsDoc) (added, removed, changed []string) {
	old := map[string]canonRT{}
	for _, r := range refRuntimes(ref) {
		old[r.ID] = canonicalRecord(r, nil)
	}
	seen := map[string]bool{}
	for _, r := range refRuntimes(doc) {
		seen[r.ID] = true
		o, ok := old[r.ID]
		n := canonicalRecord(r, nil)
		switch {
		case !ok:
			added = append(added, r.ID)
		case !o.equal(n):
			changed = append(changed, r.ID)
		}
	}
	for _, r := range refRuntimes(ref) {
		if !seen[r.ID] {
			removed = append(removed, r.ID)
		}
	}
	return added, removed, changed
}

// msgLegacyInvalid — ключ locallm.yaml для документа версии 1 (llama.server_exe, llama.default_args, models_dirs) с
// ошибкой, найденной при старте; текст без значения (Q2).
const msgLegacyInvalid = "is invalid in locallm.yaml; fix it and restart the host"
