package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// forbiddenPanelFlags — запретный список панели (§5.6 спецификации v2, PV2) по `llama-server --help`, build 12128.
// Аргумент сравнивается целиком после normalizeFlag; короткие формы — точно. Формы, которые выключают возможность
// (--no-agent, -no-ag, --no-ui-mcp-proxy, --no-webui-mcp-proxy), разрешены. Это список запретов, а не разрешений
// (решение владельца): при обновлении llama.cpp --help перечитывается и список дополняется.
var forbiddenPanelFlags = []string{
	// Пишут файлы.
	"--log-file", "--slot-save-path", "--log-prompts-dir", "-lcd", "--lookup-cache-dynamic",
	// Раздают файлы, исполняют инструменты.
	"--path", "--media-path", "--tools", "--tools-runtime", "-ag", "--agent", "--mcp-servers-config", "--mcp-servers-json",
	"--ui-mcp-proxy", "--webui-mcp-proxy", "--video-ffmpeg-dir", "--ui-config-file", "--webui-config-file",
	// Сеть и скачивание.
	"-dr", "--docker-repo", "-hff", "--hf-file", "-hft", "--hf-token", "--spec-draft-hf", "-hfd", "-hfrd", "--hf-repo-draft",
	"-mmu", "--mmproj-url", "--rpc", "--connect", "--connect-code", "--embd-gemma-default", "--fim-qwen-1.5b-default",
	"--fim-qwen-3b-default", "--fim-qwen-7b-default", "--fim-qwen-7b-spec", "--fim-qwen-14b-spec", "--fim-qwen-30b-default",
	"--gpt-oss-20b-default", "--gpt-oss-120b-default", "--vision-gemma-4b-default", "--vision-gemma-12b-default",
	// Конфликт с хостом.
	"--ssl-key-file", "--ssl-cert-file", "--api-prefix", "--reuse-port", "--sleep-idle-seconds",
	// Сразу завершают процесс.
	"-h", "--help", "--usage", "--version", "--list-devices", "--completion-bash", "-cl", "--cache-list",
	// Сложный формат значения: путь внутри FNAME:SCALE,... панель не проверяет.
	"--lora-scaled", "--control-vector-scaled",
}

var forbiddenPanel = func() map[string]bool {
	m := make(map[string]bool, len(forbiddenPanelFlags))
	for _, f := range forbiddenPanelFlags {
		m[f] = true
	}
	return m
}()

// MsgHostDirFile — отказ для исходного файла модели (run-конфиг Strata, файл списка смещений варианта) внутри
// служебной папки хоста: каталога run или папки журналов logging.dir (§6.2; общий текст config и runtime, без путей).
const MsgHostDirFile = "file cannot be inside a host service directory"

// Тексты CheckPanel (без значений, §5.5 п. 14) и причины HandOnly.Reasons.
const (
	msgPanelControl  = "control characters and empty values are not allowed from the panel"
	msgPanelEnv      = "environment variable references are not allowed from the panel (write %% for a literal %)" // не формат: в Sprintf не передаётся
	msgPanelOutside  = "file is outside models_dirs"
	msgPanelResolve  = "cannot resolve the file path"
	msgPanelShardDir = "all shards must be in the directory of the first shard"

	reasonControl  = "control character or empty value"
	reasonEnv      = "%VAR%"
	reasonPlain    = "not a plain absolute path"
	reasonOutside  = "outside models_dirs"
	reasonResolve  = "cannot resolve the path"
	reasonShardDir = "shards in different directories"
)

// panelIssue — нарушение PV1–PV7: номер элемента списка (у пути — 0), причина для HandOnly и текст для FieldError.
type panelIssue struct {
	k       int
	reason  string
	message string
}

// canonicalPath — Canonical; тесты подменяют, чтобы считать обращения к диску.
var canonicalPath = Canonical

// checkPanelPath — путь модели по PV6, PV4, PV7 и PV1 (вместе с шардами). nil — правила выполнены. Путь на чужом томе
// отвергается без обращения к диску; шарды проверяются по одному до первого, который не разрешается.
func checkPanelPath(roots []string, raw string) *panelIssue {
	if hasControlOrEmpty(raw) {
		return &panelIssue{reason: reasonControl, message: msgPanelControl}
	}
	if envRef(raw) {
		return &panelIssue{reason: reasonEnv, message: msgPanelEnv}
	}
	p := strings.ReplaceAll(raw, "%%", "%") // так значение раскроет expand: других '%' после PV4 нет
	if !plainAbsPath(p) {
		return &panelIssue{reason: reasonPlain, message: msgPanelPlain}
	}
	if !onRootVolume(roots, p) {
		return &panelIssue{reason: reasonOutside, message: msgPanelOutside}
	}
	firstDir := ""
	for i, s := range shards(p) {
		canon, err := canonicalPath(s)
		if err != nil {
			return &panelIssue{reason: reasonResolve, message: msgPanelResolve}
		}
		if !insideRoots(roots, canon) {
			return &panelIssue{reason: reasonOutside, message: msgPanelOutside}
		}
		if i == 1 {
			firstDir = filepath.Dir(canon)
		} else if !pathEqual(filepath.Dir(canon), firstDir) {
			return &panelIssue{reason: reasonShardDir, message: msgPanelShardDir}
		}
	}
	return nil
}

// checkPanelArgs — список аргументов по PV6, PV4 и PV2 (каждый элемент), затем PV7 и PV3 (значения файловых флагов,
// каждая часть --lora и --control-vector). Значение с ошибкой PV6 или PV4 как путь не проверяется.
func checkPanelArgs(roots []string, args []string) []panelIssue {
	var out []panelIssue
	bad := map[int]bool{}
	for k, a := range args {
		switch {
		case hasControlOrEmpty(a):
			out = append(out, panelIssue{k, reasonControl, msgPanelControl})
			bad[k] = true
		case envRef(a):
			out = append(out, panelIssue{k, reasonEnv, msgPanelEnv})
			bad[k] = true
		}
		if f := normalizeFlag(a); forbiddenPanel[f] {
			out = append(out, panelIssue{k, "forbidden flag " + f, "flag " + f + " cannot be set from the panel; edit models.yaml by hand"})
		}
	}
	refs, _ := fileArgRefs(args) // флаг без значения отвергает checkArgs
	for _, r := range refs {
		if bad[r.Index] {
			continue
		}
		p := strings.ReplaceAll(r.Value, "%%", "%")
		if !plainAbsPath(p) {
			out = append(out, panelIssue{r.Index, reasonPlain, r.Flag + ": value " + msgPanelPlain})
			continue
		}
		if !onRootVolume(roots, p) {
			out = append(out, panelIssue{r.Index, reasonOutside, r.Flag + ": " + msgPanelOutside})
			continue
		}
		canon, err := canonicalPath(p)
		if err != nil {
			out = append(out, panelIssue{r.Index, reasonResolve, r.Flag + ": " + msgPanelResolve})
		} else if !insideRoots(roots, canon) {
			out = append(out, panelIssue{r.Index, reasonOutside, r.Flag + ": " + msgPanelOutside})
		}
	}
	return out
}

// panelRT — рантайм документа для правил панели: вид и канонические корни (папки моделей; у strata по умолчанию —
// папка рантайма).
type panelRT struct {
	kind  string
	roots []string
}

// v2Form — документ в форме версии 2: есть раздел runtimes или привязки моделей (или он прочитан из файла версии 2).
func v2Form(d *ModelsDoc) bool {
	return d.Version == 2 || d.RuntimesSet || len(d.Runtimes) > 0 || anyRuntime(d.Models)
}

// bindingOf — рантайм модели документа: у формы версии 2 — поле runtime, иначе неявный llama (литералы и версия 1).
func bindingOf(d *ModelsDoc, m DocModel) string {
	if v2Form(d) {
		return m.Runtime
	}
	return ImplicitRuntimeID
}

// trustedRoot — канонический корень из значения, которому доверяем (опорный документ или ручной файл): %VAR%
// раскрывается, путь существует и это папка; иначе "". UNC-папку панель не открывает: корень — очищенный путь (Q8:
// тот же корень до и после перехода на версию 2).
func trustedRoot(raw string) string {
	p, err := expand(raw)
	if err != nil || !filepath.IsAbs(p) {
		return ""
	}
	if isUNC(p) {
		return filepath.Clean(p)
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return ""
	}
	canon, err := canonicalPath(p)
	if err != nil {
		return ""
	}
	return canon
}

// trustedRuntimes — рантаймы документа с корнями без правил панели (опорный документ, метки hand_only). Форма версии 1
// — один llama с корнями c.ModelsDirs (общий models_dirs, как в v2).
func trustedRuntimes(c *Config, d *ModelsDoc) map[string]panelRT {
	out := map[string]panelRT{}
	if d == nil {
		return out
	}
	if !v2Form(d) {
		out[ImplicitRuntimeID] = panelRT{kind: KindLlama, roots: c.ModelsDirs}
		return out
	}
	for _, r := range d.Runtimes {
		if _, dup := out[r.ID]; dup {
			continue
		}
		rt := panelRT{kind: r.Kind}
		dirs := r.ModelsDirs
		if len(dirs) == 0 && r.Kind == KindStrata {
			dirs = []string{r.Dir}
		}
		for _, d := range dirs {
			if root := trustedRoot(d); root != "" {
				rt.roots = append(rt.roots, root)
			}
		}
		out[r.ID] = rt
	}
	return out
}

// refRuntimes — раздел runtimes опорного документа: у версии 1 — неявный рантайм (если есть), иначе раздел как есть.
func refRuntimes(ref *ModelsDoc) []DocRuntime {
	if ref == nil {
		return nil
	}
	if !v2Form(ref) {
		if ref.Implicit != nil {
			return []DocRuntime{*ref.Implicit}
		}
		return nil
	}
	return ref.Runtimes
}

// pv8 — сведения опорного документа для исключения PV8 в контексте рантайма и поля (§5.6 v3).
type pv8 struct {
	values  map[pv8Key]bool       // (рантайм, поле, значение) у моделей опорного документа
	rtField map[pv8Key]bool       // (рантайм, поле, значение) у полей рантаймов опорного документа
	binding map[string]string     // модель → рантайм в опорном документе
	rts     map[string]panelRT    // рантаймы опорного документа с корнями
	rtDocs  map[string]DocRuntime // записи рантаймов опорного документа
	removed map[string][]string   // рантайм → корни опорного, которых нет в новом документе
}

type pv8Key struct{ rt, field, value string }

// listKey — список аргументов как одно значение ключа PV8.
func listKey(args []string) string {
	return strings.Join(args, "\x00") + "\x00" + fmt.Sprint(len(args))
}

func newPV8(c *Config, ref *ModelsDoc) *pv8 {
	p := &pv8{values: map[pv8Key]bool{}, rtField: map[pv8Key]bool{}, binding: map[string]string{},
		rts: map[string]panelRT{}, rtDocs: map[string]DocRuntime{}, removed: map[string][]string{}}
	if ref == nil {
		return p
	}
	for _, r := range refRuntimes(ref) {
		if _, dup := p.rtDocs[r.ID]; dup {
			continue
		}
		p.rtDocs[r.ID] = r
		p.rtField[pv8Key{r.ID, "dir", r.Dir}] = true
		for _, d := range r.ModelsDirs {
			p.rtField[pv8Key{r.ID, "models_dirs", d}] = true
		}
		if r.DefaultArgs != nil {
			p.rtField[pv8Key{r.ID, "default_args", listKey(*r.DefaultArgs)}] = true
		} else {
			p.rtField[pv8Key{r.ID, "default_args", "\x00nil"}] = true
		}
	}
	if v2Form(ref) {
		p.rts = trustedRuntimes(c, ref)
	} else if ref.Implicit != nil {
		// Корни — по записи неявного рантайма тем же trustedRoot, что у явного рантайма после перехода (Q8).
		rt := panelRT{kind: KindLlama}
		for _, d := range ref.Implicit.ModelsDirs {
			if root := trustedRoot(d); root != "" {
				rt.roots = append(rt.roots, root)
			}
		}
		p.rts[ImplicitRuntimeID] = rt
		p.rtDocs[ImplicitRuntimeID] = *ref.Implicit
	} else {
		// Литерал формы v2 без неявного рантайма (тесты v2): модели считаются моделями llama с корнями c.ModelsDirs.
		p.rts[ImplicitRuntimeID] = panelRT{kind: KindLlama, roots: c.ModelsDirs}
	}
	for _, m := range ref.Models {
		rt := bindingOf(ref, m)
		p.binding[m.ID] = rt
		p.values[pv8Key{rt, "path", m.Path}] = true
		p.values[pv8Key{rt, "args", listKey(m.Args)}] = true
		for _, pr := range m.Profiles {
			p.values[pv8Key{rt, "args", listKey(pr.Args)}] = true
		}
		for _, v := range m.Variants {
			p.values[pv8Key{rt, "logit_bias_file", v.LogitBiasFile}] = true
		}
	}
	return p
}

// setRemoved — корни опорного рантайма, которых нет в новом документе (условие 3 PV8).
func (p *pv8) setRemoved(doc map[string]panelRT) {
	for id, old := range p.rts {
		nw := doc[id]
		for _, r := range old.roots {
			if !slices.ContainsFunc(nw.roots, func(x string) bool { return pathEqual(x, r) }) {
				p.removed[id] = append(p.removed[id], r)
			}
		}
	}
}

// inRemoved — лежит ли значение (путь) внутри убранного корня рантайма rt. Значение раскрывается и разрешается
// Canonical (это значение опорного документа, Q3: ссылка может вести на другой том), а если файла нет — сравнивается
// очищенный путь. Сетевой путь (UNC) не на томе убранного корня не открывается.
func (p *pv8) inRemoved(rt, raw string) bool {
	roots := p.removed[rt]
	if len(roots) == 0 {
		return false
	}
	v, err := expand(raw)
	if err != nil {
		return false
	}
	return p.inRemovedPath(rt, v)
}

// inRemovedPath — inRemoved для уже раскрытого значения v (без повторного раскрытия, Q10).
func (p *pv8) inRemovedPath(rt, v string) bool {
	roots := p.removed[rt]
	if len(roots) == 0 || !filepath.IsAbs(v) || (isUNC(v) && !onRootVolume(roots, v)) {
		return false
	}
	canon, err := canonicalPath(v)
	if err != nil {
		canon = filepath.Clean(v)
	}
	return insideRoots(roots, canon) || slices.ContainsFunc(roots, func(r string) bool { return pathEqual(r, canon) })
}

// modelExempt — условия 2 и 3 PV8 для модели: привязка не сменилась и вид рантайма тот же.
func (p *pv8) modelExempt(id, rt, kind string) bool {
	if b, ok := p.binding[id]; ok && b != rt {
		return false
	}
	old, ok := p.rts[rt]
	return ok && old.kind == kind
}

// pathExempt — PV8 для пути модели (условия 1–3).
func (p *pv8) pathExempt(id, rt, kind, path string) bool {
	return p.modelExempt(id, rt, kind) && p.values[pv8Key{rt, "path", path}] && !p.inRemoved(rt, path)
}

// biasExempt — PV8 для файла списка варианта (условия 1–3): тот же файл в logit_bias_file варианта модели того же
// рантайма, привязка не сменилась, файл не внутри убранного корня.
func (p *pv8) biasExempt(id, rt, kind, file string) bool {
	return p.modelExempt(id, rt, kind) && p.values[pv8Key{rt, "logit_bias_file", file}] && !p.inRemoved(rt, file)
}

// argsExempt — PV8 для списка аргументов модели или профиля (условия 1–3; файловые аргументы — по частям).
func (p *pv8) argsExempt(id, rt, kind string, args []string) bool {
	if !p.modelExempt(id, rt, kind) || !p.values[pv8Key{rt, "args", listKey(args)}] {
		return false
	}
	return !p.argsInRemoved(rt, args)
}

// argsInRemoved — ведёт ли файловый аргумент списка в убранный корень рантайма rt (условие 3 PV8). Список сначала
// раскрывается, затем файловые значения делятся fileArgRefs (Q10: переменная может давать группу путей --lora a,b);
// список, который не раскрывается, исключения не получает.
func (p *pv8) argsInRemoved(rt string, args []string) bool {
	if len(p.removed[rt]) == 0 {
		return false
	}
	var errs []error
	expanded := expandArgs(&errs, "", args)
	if len(errs) > 0 {
		return true
	}
	refs, _ := fileArgRefs(expanded)
	for _, r := range refs {
		if p.inRemovedPath(rt, r.Value) {
			return true
		}
	}
	return false
}

// rtExempt — PV8 для поля рантайма: то же значение в том же поле рантайма с тем же id и тот же вид.
func (p *pv8) rtExempt(r DocRuntime, field, value string) bool {
	old, ok := p.rtDocs[r.ID]
	return ok && old.Kind == r.Kind && p.rtField[pv8Key{r.ID, field, value}]
}

// Тексты PV10 и PV12 (без значений).
const (
	msgPanelFolder    = "folder does not exist"
	msgPanelNetwork   = "must be a folder on a local fixed or removable disk, not a network drive"
	msgPanelUNC       = "network (UNC) folders cannot be set from the panel; edit models.yaml by hand"
	msgPanelStrataArg = "only --max-context, --kv, --kv-resident, --prefill, --spec, --spec-min-p, --vram-reserve-mib, --expert-cache can be set from the panel for a strata model; edit models.yaml by hand"

	reasonFolder    = "folder does not exist"
	reasonNetwork   = "not a local disk"
	reasonStrataArg = "engine flag not allowed from the panel"
)

// strataPanelFlags — разрешённый список PV12.
var strataPanelFlags = []string{"--max-context", "--kv", "--kv-resident", "--prefill", "--spec", "--spec-min-p", "--vram-reserve-mib", "--expert-cache"}

var strataPanelValueRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// checkStrataArgs — PV12: список из групп «флаг из разрешённого списка, ровно одно значение по правилу». Границы групп —
// как у Strata (kinds.ParseOverrides, Q12): группу открывает элемент на "--" или первый элемент списка, поэтому начало
// новой группы никогда не засчитывается значением предыдущего флага.
func checkStrataArgs(args []string) []panelIssue {
	var out []panelIssue
	for start := 0; start < len(args); {
		end := start + 1
		for end < len(args) && !strings.HasPrefix(args[end], "--") {
			end++
		}
		flag, values := args[start], args[start+1:end]
		switch {
		case !slices.Contains(strataPanelFlags, flag):
			out = append(out, panelIssue{start, reasonStrataArg, msgPanelStrataArg}) // значения группы — не отдельные ошибки
		case len(values) == 0 || !strataPanelValueRe.MatchString(values[0]):
			out = append(out, panelIssue{start, reasonStrataArg, "flag " + flag + " needs exactly one value matching " + strataPanelValueRe.String()})
		default:
			for k := start + 2; k < end; k++ { // лишние значения
				out = append(out, panelIssue{k, reasonStrataArg, msgPanelStrataArg})
			}
		}
		start = end
	}
	return out
}

// checkPanelFolder — PV10 для папки рантайма или папки моделей: PV6, PV4, PV7, не UNC, существует, локальный
// несъёмный или съёмный диск. Возвращает канонический путь папки, если правила выполнены.
func checkPanelFolder(raw string) (string, *panelIssue) {
	if hasControlOrEmpty(raw) {
		return "", &panelIssue{reason: reasonControl, message: msgPanelControl}
	}
	if envRef(raw) {
		return "", &panelIssue{reason: reasonEnv, message: msgPanelEnv}
	}
	p := strings.ReplaceAll(raw, "%%", "%")
	if !plainAbsPath(p) {
		return "", &panelIssue{reason: reasonPlain, message: msgPanelPlain}
	}
	if isUNC(p) {
		return "", &panelIssue{reason: reasonNetwork, message: msgPanelUNC}
	}
	if !localVolume(p) {
		return "", &panelIssue{reason: reasonNetwork, message: msgPanelNetwork}
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return "", &panelIssue{reason: reasonFolder, message: msgPanelFolder}
	}
	canon, err := canonicalPath(p)
	if err != nil {
		return "", &panelIssue{reason: reasonFolder, message: msgPanelFolder}
	}
	if !localVolume(canon) { // ссылка на сетевую папку (Q7): судит конечный том
		return "", &panelIssue{reason: reasonNetwork, message: msgPanelNetwork}
	}
	return canon, nil
}

// checkPanelDefaultArgs — PV10 для default_args: PV6, PV4 и PV2 по каждому элементу.
func checkPanelDefaultArgs(args []string) []panelIssue {
	var out []panelIssue
	for k, a := range args {
		switch {
		case hasControlOrEmpty(a):
			out = append(out, panelIssue{k, reasonControl, msgPanelControl})
		case envRef(a):
			out = append(out, panelIssue{k, reasonEnv, msgPanelEnv})
		}
		if f := normalizeFlag(a); forbiddenPanel[f] {
			out = append(out, panelIssue{k, "forbidden flag " + f, "flag " + f + " cannot be set from the panel; edit models.yaml by hand"})
		}
	}
	return out
}

// panelRuntimes — PV10 для раздела runtimes документа панели с исключением PV8 и корни каждого рантайма: только папки,
// прошедшие PV10 или освобождённые PV8 (их корень — по правилам ручного файла). Ошибки — по полям runtimes.<id>.*.
func panelRuntimes(c *Config, doc *ModelsDoc, ex *pv8) (map[string]panelRT, []FieldError) {
	out := map[string]panelRT{}
	var errs []FieldError
	if !v2Form(doc) {
		out[ImplicitRuntimeID] = panelRT{kind: KindLlama, roots: c.ModelsDirs}
		return out, nil
	}
	for _, r := range doc.Runtimes {
		if _, dup := out[r.ID]; dup {
			continue // повтор имени отвергает WithModels
		}
		f := "runtimes." + r.ID
		rt := panelRT{kind: r.Kind}
		dirRoot := ""
		if ex.rtExempt(r, "dir", r.Dir) {
			if r.Kind == KindStrata {
				dirRoot = trustedRoot(r.Dir)
			}
		} else if canon, is := checkPanelFolder(r.Dir); is != nil {
			errs = append(errs, FieldError{f + ".dir", is.message})
		} else {
			dirRoot = canon
		}
		for k, d := range r.ModelsDirs {
			if ex.rtExempt(r, "models_dirs", d) {
				if root := trustedRoot(d); root != "" {
					rt.roots = append(rt.roots, root)
				}
				continue
			}
			canon, is := checkPanelFolder(d)
			if is != nil {
				errs = append(errs, FieldError{fmt.Sprintf("%s.models_dirs[%d]", f, k), is.message})
				continue
			}
			rt.roots = append(rt.roots, canon)
		}
		if len(r.ModelsDirs) == 0 && r.Kind == KindStrata && dirRoot != "" {
			rt.roots = []string{dirRoot}
		}
		out[r.ID] = rt
	}
	return out, errs
}

// panelDefaultArgs — PV10 для default_args рантаймов документа панели. Исключение PV8 — тот же список в том же поле
// рантайма, и ни один файловый аргумент не ведёт в убранный корень этого рантайма (условие 3, Q11): поэтому
// проверяется после setRemoved.
func panelDefaultArgs(doc *ModelsDoc, ex *pv8) []FieldError {
	if !v2Form(doc) {
		return nil
	}
	var errs []FieldError
	seen := map[string]bool{}
	for _, r := range doc.Runtimes {
		if seen[r.ID] { // повтор имени отвергает WithModels
			continue
		}
		seen[r.ID] = true
		if r.DefaultArgs == nil {
			continue
		}
		args := *r.DefaultArgs
		if ex.rtExempt(r, "default_args", listKey(args)) && !ex.argsInRemoved(r.ID, args) {
			continue
		}
		for _, is := range checkPanelDefaultArgs(args) {
			errs = append(errs, FieldError{fmt.Sprintf("runtimes.%s.default_args[%d]", r.ID, is.k), is.message})
		}
	}
	return errs
}

// CheckPanel — правила панели для документа PUT (§5.6 спецификации v2 и v3): PV1–PV7 по корням рантайма модели,
// PV10 для полей рантаймов, PV11 и PV12 для моделей Strata, PV13 для файлов списков вариантов, с исключением PV8 в контексте рантайма и поля по опорному
// документу ref (nil — исключений нет). PV9 (SameRuntimes) проверяет вызывающий; правила MVP, §5.5 и PV5 —
// WithModels. Документ формы версии 1 (литералы тестов) — один рантайм llama с корнями c.ModelsDirs. Поля —
// models[i].path, models[i].args[k], models[i].profiles[j].args[k], models[i].variants[j].logit_bias_file,
// runtimes.<id>.*; тексты без значений. Файлы
// открываются только по значениям, прошедшим проверки текста (PV4, PV6, PV7, том корня).
func CheckPanel(c *Config, ref, doc *ModelsDoc) []FieldError {
	if doc == nil {
		return nil
	}
	ex := newPV8(c, ref)
	rts, errs := panelRuntimes(c, doc, ex)
	ex.setRemoved(rts)
	errs = append(errs, panelDefaultArgs(doc, ex)...)
	for i, m := range doc.Models {
		id := bindingOf(doc, m)
		rt, ok := rts[id]
		if !ok {
			continue // привязку к несуществующему рантайму отвергает WithModels
		}
		if !ex.pathExempt(m.ID, id, rt.kind, m.Path) {
			if is := checkPanelPath(rt.roots, m.Path); is != nil {
				errs = append(errs, FieldError{fmt.Sprintf("models[%d].path", i), is.message})
			}
		}
		check := func(args []string) []panelIssue {
			if rt.kind == KindStrata {
				return checkStrataArgs(args)
			}
			return checkPanelArgs(rt.roots, args)
		}
		if !ex.argsExempt(m.ID, id, rt.kind, m.Args) {
			for _, is := range check(m.Args) {
				errs = append(errs, FieldError{fmt.Sprintf("models[%d].args[%d]", i, is.k), is.message})
			}
		}
		for j, p := range m.Profiles {
			if ex.argsExempt(m.ID, id, rt.kind, p.Args) {
				continue
			}
			for _, is := range check(p.Args) {
				errs = append(errs, FieldError{fmt.Sprintf("models[%d].profiles[%d].args[%d]", i, j, is.k), is.message})
			}
		}
		for j, v := range m.Variants { // PV13: до чтения файла (его читает только WithModels)
			if ex.biasExempt(m.ID, id, rt.kind, v.LogitBiasFile) {
				continue
			}
			if is := checkPanelPath(rt.roots, v.LogitBiasFile); is != nil { // PV13 = правила пути модели (PV6, PV4, PV7, PV1)
				errs = append(errs, FieldError{fmt.Sprintf("models[%d].variants[%d].logit_bias_file", i, j), is.message})
			}
		}
	}
	return errs
}

// HandOnly — какие значения модели не прошли бы PV1–PV7 без исключения PV8 (§5.6): GET /api/admin/models отдаёт их
// как path_hand_only, args_hand_only, hand_only у профиля и причины.
type HandOnly struct {
	Path     bool
	Args     bool
	Profiles []bool   // по профилям документа, в их порядке
	Variants []bool   // файлы списков вариантов вне папок моделей рантайма (PV13), в порядке документа; nil — вариантов нет
	Reasons  []string // без повторов, в порядке появления; nil — причин нет
}

// HandOnlyMarks — метки для каждой модели документа: корни и правила — рантайма модели (у формы версии 1 —
// c.ModelsDirs), у модели Strata — PV11 и PV12.
func HandOnlyMarks(c *Config, doc *ModelsDoc) []HandOnly {
	if doc == nil {
		return nil
	}
	rts := trustedRuntimes(c, doc)
	out := make([]HandOnly, len(doc.Models))
	for i, m := range doc.Models {
		h := &out[i]
		h.Profiles = make([]bool, len(m.Profiles))
		if len(m.Variants) > 0 {
			h.Variants = make([]bool, len(m.Variants))
		}
		add := func(reason string) {
			if !slices.Contains(h.Reasons, reason) {
				h.Reasons = append(h.Reasons, reason)
			}
		}
		rt := rts[bindingOf(doc, m)]
		check := func(args []string) []panelIssue {
			if rt.kind == KindStrata {
				return checkStrataArgs(args)
			}
			return checkPanelArgs(rt.roots, args)
		}
		if is := checkPanelPath(rt.roots, m.Path); is != nil {
			h.Path = true
			add(is.reason)
		}
		for _, is := range check(m.Args) {
			h.Args = true
			add(is.reason)
		}
		for j, p := range m.Profiles {
			for _, is := range check(p.Args) {
				h.Profiles[j] = true
				add(is.reason)
			}
		}
		for j, v := range m.Variants {
			if is := checkPanelPath(rt.roots, v.LogitBiasFile); is != nil {
				h.Variants[j] = true
				add(is.reason)
			}
		}
	}
	return out
}

// PanelFolder — PV10 для папки, которую панель проверяет до сохранения (probe, §10.4 v3): канонический путь или
// причина отказа (текст без значений).
func PanelFolder(raw string) (string, string) {
	canon, is := checkPanelFolder(raw)
	if is != nil {
		return "", is.message
	}
	return canon, ""
}

// hasControlOrEmpty — PV6: пустая строка или символ U+0000–U+001F, U+007F (в UTF-8 это одиночные байты).
func hasControlOrEmpty(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// envRef — PV4: в строке есть '%' вне пары "%%" (пары считаются слева направо, как в expand).
func envRef(s string) bool {
	return strings.Contains(strings.ReplaceAll(s, "%%", ""), "%")
}

func insideRoots(roots []string, p string) bool {
	for _, r := range roots {
		if within(r, p) {
			return true
		}
	}
	return false
}
