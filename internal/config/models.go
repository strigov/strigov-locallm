package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// Режимы моделей (§5.1 спецификации v2).
const (
	ModeFile   = "file"   // в locallm.yaml нет ключа models: модели читаются из models_file
	ModeLegacy = "legacy" // модели в locallm.yaml, как в MVP
)

// MaxModelsFileBytes — предел размера models.yaml (§5.5 п. 10 спецификации v2).
const MaxModelsFileBytes = 1 << 20

// Остальные пределы §5.5 п. 10.
const (
	maxModels      = 256
	maxProfiles    = 32
	maxClientNames = 512
	maxArgs        = 256
	maxArgBytes    = 4 << 10
)

var profileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// ModelsDoc — документ моделей (§4.4 спецификации v2, §4.3 v3): models.yaml, models: в locallm.yaml (legacy) или тело
// PUT /api/admin/models. Строки — до раскрытия %VAR%. В документе, прочитанном из YAML, пустые списки — nil.
// RuntimesSet — тело PUT содержало ключ runtimes со значением-массивом (ПР5); Version — 1 или 2 у документа из файла
// (0 у тела PUT); Implicit — неявный рантайм llama документа версии 1 (ПР6). Эти три поля в JSON не попадают.
type ModelsDoc struct {
	Runtimes    []DocRuntime `json:"runtimes"`
	Models      []DocModel   `json:"models"`
	RuntimesSet bool         `json:"-"`
	Version     int          `json:"-"`
	Implicit    *DocRuntime  `json:"-"`
}

// DocRuntime — рантайм документа версии 2 (§5.1). DefaultArgs nil — ключа нет.
type DocRuntime struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Dir         string    `json:"dir"`
	Exe         string    `json:"exe"`
	ModelsDirs  []string  `json:"models_dirs"`
	DefaultArgs *[]string `json:"default_args"`
}

// DocModel — модель документа. Runtime "" и Variants nil в JSON не пишутся (тело PUT в форме v2, ПР5).
type DocModel struct {
	ID       string       `json:"id"`
	Runtime  string       `json:"runtime,omitempty"`
	Path     string       `json:"path"`
	Args     []string     `json:"args"`
	Profiles []DocProfile `json:"profiles"`
	Variants []DocVariant `json:"variants,omitempty"`
}

type DocProfile struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

// clone — глубокая копия рантайма документа.
func (r DocRuntime) clone() DocRuntime {
	r.ModelsDirs = slices.Clone(r.ModelsDirs)
	if r.DefaultArgs != nil {
		d := slices.Clone(*r.DefaultArgs)
		if d == nil {
			d = []string{}
		}
		r.DefaultArgs = &d
	}
	return r
}

// clone — глубокая копия документа; nil-списки остаются nil.
func (d *ModelsDoc) clone() *ModelsDoc {
	if d == nil {
		return nil
	}
	out := &ModelsDoc{Models: slices.Clone(d.Models), RuntimesSet: d.RuntimesSet, Version: d.Version}
	if d.Runtimes != nil {
		out.Runtimes = make([]DocRuntime, len(d.Runtimes))
		for i, r := range d.Runtimes {
			out.Runtimes[i] = r.clone()
		}
	}
	if d.Implicit != nil {
		im := d.Implicit.clone()
		out.Implicit = &im
	}
	for i := range out.Models {
		m := &out.Models[i]
		m.Args = slices.Clone(m.Args)
		m.Profiles = slices.Clone(m.Profiles)
		for j := range m.Profiles {
			m.Profiles[j].Args = slices.Clone(m.Profiles[j].Args)
		}
		m.Variants = slices.Clone(m.Variants)
	}
	return out
}

// ParseModelsVersion возвращает версию документа models.yaml (1 или 2) тем же разбором YAML, что и ParseModels.
// Используется установщиком (scripts/new-config.ps1) для определения версии существующего файла.
func ParseModelsVersion(data []byte) (int, error) {
	ver, _, _, errs, _ := parseModelsHeader(data)
	if ver != 0 {
		return ver, nil
	}
	if len(errs) > 0 {
		return 0, errs[0]
	}
	return 0, errors.New("version: required (write version: 1)")
}

func parseModelsHeader(data []byte) (ver int, runtimes, models *yaml.Node, errs []error, fatal bool) {
	if len(data) > MaxModelsFileBytes {
		return 0, nil, nil, []error{fmt.Errorf("file is larger than %d bytes", MaxModelsFileBytes)}, true
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return 0, nil, nil, []error{fmt.Errorf("yaml: %s", safeYAMLError(err.Error()))}, true
	}
	if root.Kind == 0 || len(root.Content) == 0 { // пустой файл или только комментарии
		return 0, nil, nil, []error{errors.New("version: required (write version: 1)")}, true
	}
	top := root.Content[0]
	if top.Kind != yaml.MappingNode {
		return 0, nil, nil, []error{fmt.Errorf("line %d: must be a mapping with version and models", top.Line)}, true
	}
	var version *yaml.Node
	seen := map[string]bool{}
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		if seen[k.Value] {
			errs = append(errs, fmt.Errorf("line %d: duplicate key %q", k.Line, k.Value))
			continue
		}
		seen[k.Value] = true
		switch k.Value {
		case "version":
			version = v
		case "runtimes":
			runtimes = v
		case "models":
			models = v
		default:
			errs = append(errs, fmt.Errorf("line %d: unknown key %q", k.Line, k.Value))
		}
	}
	if version == nil {
		errs = append(errs, errors.New("version: required (write version: 1)"))
	} else if version.Kind == yaml.ScalarNode && version.ShortTag() == "!!int" && (version.Value == "1" || version.Value == "2") {
		ver = int(version.Value[0] - '0')
	} else {
		errs = append(errs, fmt.Errorf("version (line %d): must be 1 or 2", version.Line))
	}
	return ver, runtimes, models, errs, false
}

// ParseModels разбирает models.yaml (§5.1 v3, §5.3 v2): обязательный version (1 или 2); раздел runtimes и поле runtime
// модели — только в версии 2, где runtime обязателен; без models каталог пуст. Ставит Version. При ошибках документ nil.
func ParseModels(data []byte) (*ModelsDoc, []error) {
	ver, runtimes, models, errs, fatal := parseModelsHeader(data)
	if fatal {
		return nil, errs
	}
	var rts []DocRuntime
	if runtimes != nil {
		if ver == 1 {
			errs = append(errs, fmt.Errorf("runtimes (line %d): only in version 2", runtimes.Line))
		} else {
			var rerrs []error
			rts, rerrs = decodeRuntimesNode(runtimes)
			errs = append(errs, rerrs...)
		}
	}
	doc := &ModelsDoc{}
	if models != nil {
		var merrs []error
		doc, merrs = decodeModels(models, ver == 2)
		errs = append(errs, merrs...)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	doc.Runtimes, doc.Version = rts, ver
	return doc, nil
}

// decodeRuntimesNode разбирает раздел runtimes (§5.1): имя → kind, dir, exe, models_dirs, default_args. Порядок файла
// сохраняется; повтор имени, повтор и неизвестный ключ, ключ чужого вида (exe и default_args у strata) — ошибки.
// Пустой список default_args — указатель на пустой список (ключ есть), пустой models_dirs — nil.
func decodeRuntimesNode(n *yaml.Node) ([]DocRuntime, []error) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, []error{fmt.Errorf("runtimes (line %d): must be a mapping of runtime name to settings", n.Line)}
	}
	var errs []error
	var out []DocRuntime
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		id := k.Value
		if seen[id] {
			errs = append(errs, fmt.Errorf("runtimes.%s (line %d): duplicate runtime name", id, k.Line))
			continue
		}
		seen[id] = true
		r := DocRuntime{ID: id}
		if v.Kind != yaml.MappingNode {
			errs = append(errs, fmt.Errorf("runtimes.%s (line %d): must be a mapping with kind and dir", id, v.Line))
			out = append(out, r)
			continue
		}
		keys := map[string]*yaml.Node{}
		for j := 0; j+1 < len(v.Content); j += 2 {
			fk, fv := v.Content[j], v.Content[j+1]
			if keys[fk.Value] != nil {
				errs = append(errs, fmt.Errorf("runtimes.%s (line %d): duplicate key %q", id, fk.Line, fk.Value))
				continue
			}
			keys[fk.Value] = fk
			field := "runtimes." + id + "." + fk.Value
			switch fk.Value {
			case "kind":
				decodeString(&errs, field, fv, &r.Kind)
			case "dir":
				decodeString(&errs, field, fv, &r.Dir)
			case "exe":
				decodeString(&errs, field, fv, &r.Exe)
			case "models_dirs":
				r.ModelsDirs = decodeArgs(&errs, field, fv)
			case "default_args":
				a := decodeArgs(&errs, field, fv)
				if a == nil {
					a = []string{}
				}
				r.DefaultArgs = &a
			default:
				errs = append(errs, fmt.Errorf("runtimes.%s (line %d): unknown key %q", id, fk.Line, fk.Value))
			}
		}
		if r.Kind == KindStrata {
			for _, key := range []string{"exe", "default_args"} {
				if fk := keys[key]; fk != nil {
					errs = append(errs, fmt.Errorf("runtimes.%s.%s (line %d): only for kind llama", id, key, fk.Line))
				}
			}
		}
		out = append(out, r)
	}
	return out, errs
}

// decodeString — строковое значение поля; текст ошибки yaml.v3 не берётся (см. decodeArgs).
func decodeString(errs *[]error, field string, n *yaml.Node, out *string) {
	if n.Kind != yaml.ScalarNode || n.Decode(out) != nil {
		*errs = append(*errs, fmt.Errorf("%s (line %d): must be a string", field, n.Line))
	}
}

// decodeModelsNode разбирает узел models в locallm.yaml (legacy): схема версии 1, поля runtime нет.
func decodeModelsNode(n *yaml.Node) (*ModelsDoc, []error) { return decodeModels(n, false) }

// decodeModels разбирает узел models (§5.3): один декодер для models.yaml и для models: в locallm.yaml (legacy).
// Порядок файла сохраняется; повторы и неизвестные ключи — ошибки (yaml.v3 не проверяет повторы в yaml.Node).
// v2 — поле runtime допустимо и обязательно (§5.1). Отсутствующий узел и null — пустой документ. При ошибках nil.
func decodeModels(n *yaml.Node, v2 bool) (*ModelsDoc, []error) {
	doc := &ModelsDoc{}
	if n == nil || n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null") {
		return doc, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, []error{fmt.Errorf("models (line %d): must be a mapping of model id to settings", n.Line)}
	}
	var errs []error
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		id := k.Value
		if seen[id] {
			errs = append(errs, fmt.Errorf("models.%s (line %d): duplicate model id", id, k.Line))
			continue
		}
		seen[id] = true
		m := DocModel{ID: id}
		switch {
		case v.Kind == yaml.ScalarNode && v.ShortTag() == "!!null":
		case v.Kind != yaml.MappingNode:
			errs = append(errs, fmt.Errorf("models.%s (line %d): must be a mapping with path, args and profiles", id, v.Line))
		default:
			keys := map[string]bool{}
			for j := 0; j+1 < len(v.Content); j += 2 {
				fk, fv := v.Content[j], v.Content[j+1]
				if keys[fk.Value] {
					errs = append(errs, fmt.Errorf("models.%s (line %d): duplicate key %q", id, fk.Line, fk.Value))
					continue
				}
				keys[fk.Value] = true
				switch {
				case fk.Value == "runtime" && v2:
					decodeString(&errs, "models."+id+".runtime", fv, &m.Runtime)
				case fk.Value == "path":
					if err := fv.Decode(&m.Path); err != nil { // текст err не берётся: см. decodeArgs
						errs = append(errs, fmt.Errorf("models.%s.path (line %d): must be a string", id, fv.Line))
					}
				case fk.Value == "args":
					m.Args = decodeArgs(&errs, "models."+id+".args", fv)
				case fk.Value == "profiles":
					m.Profiles = decodeProfiles(&errs, id, fv)
				case fk.Value == "variants" && v2:
					m.Variants = decodeVariants(&errs, id, fv)
				default:
					errs = append(errs, fmt.Errorf("models.%s (line %d): unknown key %q", id, fk.Line, fk.Value))
				}
			}
		}
		if v2 && m.Runtime == "" {
			errs = append(errs, fmt.Errorf("models.%s (line %d): runtime is required in version 2", id, k.Line))
		}
		doc.Models = append(doc.Models, m)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return doc, nil
}

// decodeArgs — список строк; пустой список — nil. Текст ошибки yaml.v3 в сообщение не берётся: в ошибки типа
// («cannot unmarshal !!str `TOKEN123` into []string») и тега («cannot decode !!str `TOKEN123` as a !!int») v3.0.1
// вставляет само значение (§5.5 п. 14 спецификации v2). Вместо него — поле, строка и ожидаемый тип.
func decodeArgs(errs *[]error, field string, n *yaml.Node) []string {
	var a []string
	if err := n.Decode(&a); err != nil {
		*errs = append(*errs, fmt.Errorf("%s (line %d): must be a list of strings", field, n.Line))
		return nil
	}
	if len(a) == 0 {
		return nil
	}
	return a
}

// decodeProfiles — profiles: имя → список аргументов (§5.4) в порядке файла; пустая карта и null — nil.
func decodeProfiles(errs *[]error, id string, n *yaml.Node) []DocProfile {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		*errs = append(*errs, fmt.Errorf("models.%s.profiles (line %d): must be a mapping of profile name to an argument list", id, n.Line))
		return nil
	}
	var out []DocProfile
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if seen[k.Value] {
			*errs = append(*errs, fmt.Errorf("models.%s.profiles.%s (line %d): duplicate profile name", id, k.Value, k.Line))
			continue
		}
		seen[k.Value] = true
		out = append(out, DocProfile{Name: k.Value, Args: decodeArgs(errs, "models."+id+".profiles."+k.Value, v)})
	}
	return out
}

// fieldStyle — как называть поля в ошибках каталога и писать тексты ошибок пути.
type fieldStyle int

const (
	fileStyle    fieldStyle = iota // старт и перенос: поля по ключам файла, тексты путей MVP (с путём)
	apiStyle                       // PUT /api/admin/models: поля по индексам документа, тексты путей без значений
	fileAPIStyle                   // «Применить файл» и GET /api/admin/models: поля по ключам файла, тексты без значений
)

// valueFree — тексты ошибок пути без значений (FR1-D1 ledger первого плана): их видит клиент API.
func (s fieldStyle) valueFree() bool { return s != fileStyle }

// model — поле модели: "models.<id>" или "models[i]"; к нему добавляются ".path", ".args", ".profiles".
func (s fieldStyle) model(i int, m DocModel) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d]", i)
	}
	return "models." + m.ID
}

// id — поле имени модели: "models.<id>" или "models[i].id".
func (s fieldStyle) id(i int, m DocModel) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d].id", i)
	}
	return "models." + m.ID
}

// profileName — поле имени профиля: "models.<id>.profiles.<имя>" или "models[i].profiles[j].name".
func (s fieldStyle) profileName(i int, m DocModel, j int, p DocProfile) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d].profiles[%d].name", i, j)
	}
	return "models." + m.ID + ".profiles." + p.Name
}

// profileArgs — поле списка профиля (к нему добавляется "[k]"): "models.<id>.profiles.<имя>" или "models[i].profiles[j].args".
func (s fieldStyle) profileArgs(i int, m DocModel, j int, p DocProfile) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d].profiles[%d].args", i, j)
	}
	return "models." + m.ID + ".profiles." + p.Name
}

// built — результат сборки каталога: имена запуска, рантаймы, предупреждения моделей Strata (ПР8) и строки журнала.
type built struct {
	models        []Model
	runtimes      []Runtime
	modelWarnings map[string][]string
	warnings      []string
	biasLists     []BiasList // прочитанные файлы списков смещений (§14)
}

// catalog — развёрнутый каталог (§5.4 v2, §5.5 v3): рантаймы и модели в порядке документа, у каждой модели базовый
// вариант, затем профили; каждое имя запуска получает свежую копию описания своего рантайма (§4.4, K13).
// v1 — схема версии 1: все модели относятся к неявному рантайму implicit (nil — рантайма нет: нулевой RT и
// default_args def, как в v2). Строки раскрываются (%VAR%); ошибки — FieldError.
func catalog(doc *ModelsDoc, v1 bool, implicit *Runtime, def []string, hostDirs []hostDir, style fieldStyle) (built, []error) {
	var b built
	var errs []error
	byID := map[string]*Runtime{}
	if v1 {
		if implicit != nil {
			b.runtimes = []Runtime{*implicit}
		}
	} else {
		var rerrs []error
		var warns []string
		b.runtimes, rerrs, warns = buildRuntimes(doc.Runtimes, style)
		errs = append(errs, rerrs...)
		b.warnings = append(b.warnings, warns...)
	}
	for i := range b.runtimes {
		byID[b.runtimes[i].ID] = &b.runtimes[i]
	}
	// Структурные пределы — до разворачивания имён и чтения файлов: сгенерированный файл сверх пределов не должен
	// разворачиваться в сотни тысяч сочетаний профилей и вариантов (п. 24).
	if lerrs := catalogLimits(doc, style); lerrs != nil {
		return b, append(errs, lerrs...)
	}
	var bc biasCache             // файлы списков смещений этой сборки: один файл — один срез (§8.2)
	owner := map[string]string{} // имя для клиентов → поле, которое его заняло
	claim := func(name, field string) {
		if prev, ok := owner[name]; ok {
			errs = append(errs, FieldError{field, fmt.Sprintf("name %q is already used by %s", name, prev)})
			return
		}
		owner[name] = field
	}
	for i, dm := range doc.Models {
		mf := style.model(i, dm)
		idField := style.id(i, dm)
		if !modelIDRe.MatchString(dm.ID) {
			errs = append(errs, FieldError{idField, fmt.Sprintf("invalid model id (must match %s)", modelIDRe)})
		}
		// Порядок каталога (§8.1): базовое имя, его варианты, затем каждый профиль и его варианты.
		checkVariantNames(&errs, i, dm, style)
		long := map[int]bool{}
		claim(dm.ID, idField)
		claimVariants(&errs, claim, long, i, dm, dm.ID, style)
		for j, dp := range dm.Profiles {
			nameField := style.profileName(i, dm, j, dp)
			name := dm.ID + "-" + dp.Name
			if !profileNameRe.MatchString(dp.Name) {
				errs = append(errs, FieldError{nameField, fmt.Sprintf("invalid profile name (must match %s)", profileNameRe)})
			} else if len(name) > 64 {
				errs = append(errs, FieldError{nameField, fmt.Sprintf("client name %q is longer than 64 characters", name)})
			}
			claim(name, nameField)
			claimVariants(&errs, claim, long, i, dm, name, style)
		}
		var rt *Runtime
		if v1 {
			rt = implicit
		} else {
			switch {
			case dm.Runtime == "":
				errs = append(errs, FieldError{mf + ".runtime", "runtime is required"})
				continue
			case byID[dm.Runtime] == nil:
				errs = append(errs, FieldError{mf + ".runtime", "runtime is not defined in runtimes"})
				continue
			}
			rt = byID[dm.Runtime]
		}
		var ms []Model
		var merrs []error
		switch {
		case rt == nil:
			ms, merrs = llamaModel(dm, i, nil, def, style)
		case rt.Kind == KindStrata && rt.Available:
			var w map[string][]string
			ms, w, merrs = strataModel(dm, i, rt, hostDirs, style)
			for k, v := range w {
				if b.modelWarnings == nil {
					b.modelWarnings = map[string][]string{}
				}
				b.modelWarnings[k] = v
			}
		case !rt.Available:
			ms, merrs = unavailableModel(dm, i, rt, hostDirs, style)
		default:
			ms, merrs = llamaModel(dm, i, rt, rt.DefaultArgs, style)
		}
		errs = append(errs, merrs...)
		buildVariants(&errs, &bc, ms, i, dm, rt == nil || rt.Available, hostDirs, style)
		b.models = append(b.models, ms...)
	}
	b.biasLists = bc.lists
	return b, errs
}

// msgClientNames — текст предела имён для клиентов (п. 24).
var msgClientNames = fmt.Sprintf("at most %d client names (models, profiles and variants together)", maxClientNames)

// catalogLimits — пределы §5.5 п. 10 v2 и п. 24 v3 по структуре документа: число моделей, профилей и вариантов
// у модели, число имён для клиентов. Ничего не разворачивает и не читает; nil — пределы соблюдены.
func catalogLimits(doc *ModelsDoc, style fieldStyle) []error {
	var errs []error
	if len(doc.Models) > maxModels {
		errs = append(errs, FieldError{"models", fmt.Sprintf("at most %d models", maxModels)})
	}
	names := 0
	for i, dm := range doc.Models {
		if len(dm.Profiles) > maxProfiles {
			errs = append(errs, FieldError{style.model(i, dm) + ".profiles", fmt.Sprintf("at most %d profiles", maxProfiles)})
		}
		if len(dm.Variants) > maxVariants {
			errs = append(errs, FieldError{style.model(i, dm) + ".variants", fmt.Sprintf("at most %d variants", maxVariants)})
		}
		names += clientNames(dm)
	}
	if names > maxClientNames {
		errs = append(errs, FieldError{"models", msgClientNames})
	}
	return errs
}

// rtSpec — свежая копия описания рантайма; nil — нулевое описание (литералы и рантайм без server_exe).
func rtSpec(rt *Runtime) RuntimeSpec {
	if rt == nil {
		return RuntimeSpec{}
	}
	return rt.spec()
}

// llamaModel — имена запуска модели llama (§5.5 п. 18): правила MVP §5.3 и v2 §5.5 с default_args def рантайма.
func llamaModel(dm DocModel, i int, rt *Runtime, def []string, style fieldStyle) ([]Model, []error) {
	var errs []error
	var out []Model
	mf := style.model(i, dm)
	path := ""
	if dm.Path == "" {
		errs = append(errs, FieldError{mf + ".path", "required"})
	} else {
		n := len(errs)
		path = expandField(&errs, mf+".path", dm.Path)
		if len(errs) == n {
			checkModelPath(&errs, mf+".path", path, style.valueFree())
		}
	}
	margs := checkList(&errs, mf+".args", dm.Args)
	ctx, ctxErr := contextLength(def, margs)
	if ctxErr != nil {
		errs = append(errs, FieldError{mf, ctxErr.Error()})
	}
	out = append(out, Model{ID: dm.ID, Base: dm.ID, RT: rtSpec(rt), Path: path, Args: append([]string{}, margs...), ContextLength: ctx})
	for j, dp := range dm.Profiles {
		argsField := style.profileArgs(i, dm, j, dp)
		all := append(append([]string{}, margs...), checkList(&errs, argsField, dp.Args)...)
		pctx := ctx
		if ctxErr == nil { // ошибка -c в args модели уже названа у модели
			var err error
			if pctx, err = contextLength(def, all); err != nil {
				errs = append(errs, FieldError{argsField, err.Error()})
			}
		}
		out = append(out, Model{ID: dm.ID + "-" + dp.Name, Base: dm.ID, Profile: dp.Name, RT: rtSpec(rt), Path: path, Args: all, ContextLength: pctx})
	}
	return out, errs
}

// unavailableModel — имена запуска модели недоступного рантайма (§5.5 п. 23): пункты 18–21 пропускаются, файлы не
// читаются; проверяются только пределы, раскрытие %VAR% и местоположение run-конфига Strata (§6.2). Контекст llama — по -c без проверки, у strata — 0.
func unavailableModel(dm DocModel, i int, rt *Runtime, hostDirs []hostDir, style fieldStyle) ([]Model, []error) {
	var errs []error
	mf := style.model(i, dm)
	n := len(errs)
	path := expandField(&errs, mf+".path", dm.Path)
	// §6.2: местоположение run-конфига Strata проверяется и у недоступного рантайма (без чтения; .gguf llama не трогаем)
	if len(errs) == n && rt.Kind == KindStrata && hostDirSource(path, hostDirs) {
		errs = append(errs, FieldError{mf + ".path", MsgHostDirFile})
	}
	checkListLimits(&errs, mf+".args", dm.Args)
	margs := expandArgs(&errs, mf+".args", dm.Args)
	ctxOf := func(args []string) int {
		if rt.Kind != KindLlama {
			return 0
		}
		n, _ := contextLength(rt.DefaultArgs, args)
		return n
	}
	out := []Model{{ID: dm.ID, Base: dm.ID, RT: rt.spec(), Path: path, Args: append([]string{}, margs...), ContextLength: ctxOf(margs)}}
	for j, dp := range dm.Profiles {
		argsField := style.profileArgs(i, dm, j, dp)
		checkListLimits(&errs, argsField, dp.Args)
		all := append(append([]string{}, margs...), expandArgs(&errs, argsField, dp.Args)...)
		out = append(out, Model{ID: dm.ID + "-" + dp.Name, Base: dm.ID, Profile: dp.Name, RT: rt.spec(), Path: path, Args: all, ContextLength: ctxOf(all)})
	}
	return out, errs
}

// strataModel — имена запуска модели Strata (§5.5 п. 19–21): run-конфиг (п. 19), переопределения (п. 20, §6.4),
// контекст, картинки и предупреждения (п. 21, §6.6). Args имени запуска — args модели, затем args профиля.
func strataModel(dm DocModel, i int, rt *Runtime, hostDirs []hostDir, style fieldStyle) ([]Model, map[string][]string, []error) {
	var errs []error
	mf := style.model(i, dm)
	var rc *kinds.RunConfig
	path := ""
	if dm.Path == "" {
		errs = append(errs, FieldError{mf + ".path", "required"})
	} else {
		n := len(errs)
		path = expandField(&errs, mf+".path", dm.Path)
		if len(errs) == n {
			if hostDirSource(path, hostDirs) {
				errs = append(errs, FieldError{mf + ".path", MsgHostDirFile})
			} else {
				var err error
				if rc, err = kinds.ReadRunConfig(path); err != nil {
					errs = append(errs, runConfigError(mf+".path", err))
				}
			}
		}
	}
	checkListLimits(&errs, mf+".args", dm.Args)
	margs := expandArgs(&errs, mf+".args", dm.Args)
	_, merr := kinds.ParseOverrides(margs)
	if merr != nil {
		errs = append(errs, FieldError{mf + ".args", merr.Error()})
	}
	warns := map[string][]string{}
	name := func(id string, model, profile []string, field string) (int, bool) {
		if rc == nil {
			return 0, false
		}
		ins, err := kinds.Inspect(rc, model, profile)
		if err != nil {
			errs = append(errs, FieldError{field, err.Error()})
			return 0, false
		}
		if len(ins.Warnings) > 0 {
			warns[id] = ins.Warnings
		}
		return ins.ContextLength, ins.Vision
	}
	var out []Model
	ctx, vision := 0, false
	if merr == nil {
		ctx, vision = name(dm.ID, margs, nil, mf+".args")
	}
	out = append(out, Model{ID: dm.ID, Base: dm.ID, RT: rt.spec(), Path: path, Args: append([]string{}, margs...), ContextLength: ctx, Vision: vision})
	for j, dp := range dm.Profiles {
		argsField := style.profileArgs(i, dm, j, dp)
		checkListLimits(&errs, argsField, dp.Args)
		pargs := expandArgs(&errs, argsField, dp.Args)
		pctx, pvision := ctx, vision
		if _, err := kinds.ParseOverrides(pargs); err != nil {
			errs = append(errs, FieldError{argsField, err.Error()})
		} else if merr == nil {
			pctx, pvision = name(dm.ID+"-"+dp.Name, margs, pargs, argsField)
		}
		out = append(out, Model{ID: dm.ID + "-" + dp.Name, Base: dm.ID, Profile: dp.Name, RT: rt.spec(), Path: path,
			Args: append(append([]string{}, margs...), pargs...), ContextLength: pctx, Vision: pvision})
	}
	return out, warns, errs
}

// runConfigError — ошибка п. 19 §5.5 у поля пути модели: поле run-конфига и причина, без содержимого файла.
func runConfigError(field string, err error) FieldError {
	var fe *kinds.FieldError
	if errors.As(err, &fe) {
		if fe.Field == "path" {
			return FieldError{field, fe.Reason}
		}
		return FieldError{field, "run config " + fe.Field + ": " + fe.Reason}
	}
	return FieldError{field, "cannot read the run config"}
}

// checkList — список аргументов модели или профиля: пределы §5.5 п. 10, раскрытие %VAR%, правила MVP §5.3 п. 4–6
// и §5.5 п. 11. Возвращает раскрытый список.
func checkList(errs *[]error, field string, args []string) []string {
	checkListLimits(errs, field, args)
	out := expandArgs(errs, field, args)
	checkArgs(errs, field, out)
	return out
}

// checkListLimits — пределы §5.5 п. 10 для одного списка аргументов (args модели, args профиля, llama.default_args):
// не больше maxArgs элементов, каждый не длиннее maxArgBytes байт до раскрытия %VAR%. Значения в текст не попадают.
func checkListLimits(errs *[]error, field string, args []string) {
	if len(args) > maxArgs {
		*errs = append(*errs, FieldError{field, fmt.Sprintf("at most %d arguments", maxArgs)})
	}
	for k, a := range args {
		if len(a) > maxArgBytes {
			*errs = append(*errs, FieldError{fmt.Sprintf("%s[%d]", field, k), fmt.Sprintf("argument is longer than %d bytes", maxArgBytes)})
		}
	}
}

// WithModels — копия конфига с каталогом из документа API (§4.4, §5.9 спецификации v2): глобальные поля те же
// (неглубокая копия: они не меняются всё время жизни процесса), документ копируется глубоко. Проверяются правила
// MVP §5.3 и §5.5 v2, §5.5 v3, кроме п. 13 (CheckDefault). Поля ошибок — в стиле документа API.
// Документ без раздела runtimes и без привязок моделей (литерал формы v2, ПР5) читается по схеме версии 1 с неявным
// рантаймом конфига; тело PUT доходит сюда только после шага 5a (CompleteV2Form) и читается по схеме версии 2.
func (c *Config) WithModels(doc *ModelsDoc) (*Config, []FieldError) {
	d := doc.clone()
	if d == nil {
		d = &ModelsDoc{}
	}
	v1 := d.Version == 1 || (d.Version == 0 && !d.RuntimesSet && len(d.Runtimes) == 0 && !anyRuntime(d.Models))
	if v1 && c.DocVersion == 2 { // переход с версии 2 на 1: ключи неявного рантайма проверяются сейчас (Q2)
		n := *c
		if errs := n.applyLegacy(); errs != nil {
			return nil, legacyFieldErrors(errs)
		}
		c = &n
	}
	var implicit *Runtime
	var implicitDoc *DocRuntime
	if v1 && c.Llama.ServerExe != "" {
		implicit, implicitDoc = implicitRuntime(c)
	}
	b, errs := catalog(d, v1, implicit, c.Llama.DefaultArgs, hostDirsWalk(c), apiStyle)
	if len(errs) > 0 {
		return nil, fieldErrors(errs)
	}
	n := *c
	d.RuntimesSet = false
	if v1 {
		d.Version, d.Implicit = 1, implicitDoc
	} else {
		d.Version, d.Implicit = 2, nil
	}
	n.ModelsDoc, n.DocVersion = d, d.Version
	n.Models, n.Runtimes, n.ModelWarnings, n.BiasLists = b.models, b.runtimes, b.modelWarnings, b.biasLists
	return &n, nil
}

// applyLegacy — раскрытие и проверки ключей неявного рантайма (llama.server_exe, llama.default_args, models_dirs) по
// сырым значениям locallm.yaml (Q2): при сборке документа версии 1 или режима legacy и при переходе с версии 2 на 1.
// Успех — значения в c, предупреждения models_dirs в начале c.Warnings; ошибки — c не меняется.
func (c *Config) applyLegacy() []error {
	var errs []error
	var warns []string
	exe := expandField(&errs, "llama.server_exe", c.Llama.ServerExeSource)
	def := slices.Clone(defaultArgs)
	if c.Llama.defaultArgsSet {
		checkListLimits(&errs, "llama.default_args", c.Llama.DefaultArgsSource)
		def = expandArgs(&errs, "llama.default_args", c.Llama.DefaultArgsSource)
	}
	dirs := expandArgs(&errs, "models_dirs", c.ModelsDirsSource)
	checkArgs(&errs, "llama.default_args", def)
	dirs = checkModelsDirs(&errs, &warns, dirs)
	if len(errs) > 0 {
		return errs
	}
	c.Llama.ServerExe, c.Llama.DefaultArgs, c.ModelsDirs = exe, def, dirs
	c.Warnings = append(warns, c.Warnings...)
	return nil
}

// legacyFieldErrors — ошибки ключей неявного рантайма для API (Q2): поле из ошибки старта, текст без значения.
func legacyFieldErrors(errs []error) []FieldError {
	out := make([]FieldError, len(errs))
	for i, err := range errs {
		var fe FieldError
		field := "locallm.yaml"
		if errors.As(err, &fe) {
			field = fe.Field
		} else if f, _, ok := strings.Cut(err.Error(), ": "); ok {
			field = f
		}
		out[i] = FieldError{field, msgLegacyInvalid}
	}
	return out
}

// anyRuntime — есть ли модель с привязкой к рантайму.
func anyRuntime(ms []DocModel) bool {
	for _, m := range ms {
		if m.Runtime != "" {
			return true
		}
	}
	return false
}

// CheckLimits — пределы §5.5 п. 10 v2 и §5.1 v3 для документа API до любых обращений к диску (шаг 3 PUT, §9.5
// спецификации v2): число рантаймов и их папок моделей, число моделей, профилей и имён для клиентов, число и длина
// аргументов. Поля — в стиле документа API, значения в текст не попадают. nil — пределы соблюдены.
func CheckLimits(doc *ModelsDoc) []FieldError {
	if doc == nil {
		return nil
	}
	var errs []error
	if len(doc.Runtimes) > maxRuntimes {
		errs = append(errs, FieldError{"runtimes", fmt.Sprintf("at most %d runtimes", maxRuntimes)})
	}
	for _, r := range doc.Runtimes {
		f := "runtimes." + r.ID
		if len(r.ModelsDirs) > maxRuntimeModelsDirs {
			errs = append(errs, FieldError{f + ".models_dirs", fmt.Sprintf("at most %d entries", maxRuntimeModelsDirs)})
		}
		for k, d := range r.ModelsDirs {
			if len(d) > maxArgBytes {
				errs = append(errs, FieldError{fmt.Sprintf("%s.models_dirs[%d]", f, k), fmt.Sprintf("value is longer than %d bytes", maxArgBytes)})
			}
		}
		if len(r.Dir) > maxArgBytes {
			errs = append(errs, FieldError{f + ".dir", fmt.Sprintf("value is longer than %d bytes", maxArgBytes)})
		}
		if r.DefaultArgs != nil {
			checkListLimits(&errs, f+".default_args", *r.DefaultArgs)
		}
	}
	if len(doc.Models) > maxModels {
		errs = append(errs, FieldError{"models", fmt.Sprintf("at most %d models", maxModels)})
	}
	names := 0
	for i, m := range doc.Models {
		checkListLimits(&errs, fmt.Sprintf("models[%d].args", i), m.Args)
		if len(m.Variants) > maxVariants {
			errs = append(errs, FieldError{fmt.Sprintf("models[%d].variants", i), fmt.Sprintf("at most %d variants", maxVariants)})
		}
		for j, v := range m.Variants {
			if len(v.LogitBiasFile) > maxArgBytes {
				errs = append(errs, FieldError{fmt.Sprintf("models[%d].variants[%d].logit_bias_file", i, j), fmt.Sprintf("value is longer than %d bytes", maxArgBytes)})
			}
		}
		if len(m.Profiles) > maxProfiles {
			errs = append(errs, FieldError{fmt.Sprintf("models[%d].profiles", i), fmt.Sprintf("at most %d profiles", maxProfiles)})
		}
		for j, p := range m.Profiles {
			checkListLimits(&errs, fmt.Sprintf("models[%d].profiles[%d].args", i, j), p.Args)
		}
		names += clientNames(m)
	}
	if names > maxClientNames {
		errs = append(errs, FieldError{"models", msgClientNames})
	}
	if len(errs) == 0 {
		return nil
	}
	return fieldErrors(errs)
}

// ReadModelsFile читает models_file (§5.7 спецификации v2; старт, PUT, «Применить файл», GET /api/admin/models).
// В памяти остаётся не больше MaxModelsFileBytes+1 байт: больший файл отвергнет ParseModels по размеру. ETag считается
// потоком по всему файлу — тот же, что сверяет WriteFileAtomic (F3-D1 ledger первого плана). Файла нет —
// (nil, "absent", false, nil).
func ReadModelsFile(path string) (data []byte, etag string, exists bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ETag(nil, false), false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	defer f.Close()
	h := sha256.New()
	buf := &capBuffer{max: MaxModelsFileBytes + 1}
	if _, err := io.Copy(io.MultiWriter(h, buf), f); err != nil {
		return nil, "", false, err
	}
	return buf.b, `"sha256:` + hex.EncodeToString(h.Sum(nil)) + `"`, true, nil
}

// capBuffer — первые max байт потока; остальное отбрасывается без ошибки.
type capBuffer struct {
	b   []byte
	max int
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// readModelsLimited — чтение models_file при старте (Load): как ReadModelsFile; файла нет — fs.ErrNotExist.
func readModelsLimited(path string) ([]byte, error) {
	data, _, exists, err := ReadModelsFile(path)
	if err == nil && !exists {
		return nil, fs.ErrNotExist
	}
	return data, err
}

// WithModelsFile — копия конфига с каталогом из байтов models_file (§5.9 спецификации v2: «Применить файл», опорный
// документ PV8, GET /api/admin/models): правила старта, включая CheckDefault; режим file; ETag — от data. exists ==
// false — файла нет, каталог пуст. Поля — по ключам файла, тексты путей без значений; ошибки разбора — с полем
// models_file. Неявный рантайм (§5.4) — из llama.server_exe действующего конфига, только у версии 1 и без файла
// (ПР6). nil ошибок — проверка пройдена.
func (c *Config) WithModelsFile(data []byte, exists bool) (*Config, []FieldError) {
	doc := &ModelsDoc{Version: 1}
	if exists {
		d, errs := ParseModels(data)
		if errs != nil {
			out := make([]FieldError, len(errs))
			for i, err := range errs {
				out[i] = FieldError{"models_file", err.Error()}
			}
			return nil, out
		}
		doc = d
	}
	v1 := doc.Version == 1
	if v1 && c.DocVersion == 2 { // переход с версии 2 на 1 (Q2)
		n := *c
		if errs := n.applyLegacy(); errs != nil {
			return nil, legacyFieldErrors(errs)
		}
		c = &n
	}
	var implicit *Runtime
	var serr []error
	if v1 && c.Llama.ServerExe != "" && checkFileValueFree(&serr, "llama.server_exe", c.Llama.ServerExe) {
		implicit, doc.Implicit = implicitRuntime(c)
	}
	b, errs := catalog(doc, v1, implicit, c.Llama.DefaultArgs, hostDirsWalk(c), fileAPIStyle)
	if len(errs) > 0 {
		return nil, fieldErrors(errs)
	}
	if v1 && c.Llama.ServerExe == "" && len(doc.Models) > 0 {
		serr = append(serr, FieldError{"llama.server_exe", "required"})
	}
	if len(serr) > 0 {
		return nil, fieldErrors(serr)
	}
	n := *c
	n.ModelsMode, n.ModelsDoc, n.ModelsETag, n.DocVersion = ModeFile, doc, ETag(data, exists), doc.Version
	n.Models, n.Runtimes, n.ModelWarnings, n.BiasLists = b.models, b.runtimes, b.modelWarnings, b.biasLists
	if fe := CheckDefault(&n); fe != nil {
		return nil, []FieldError{*fe}
	}
	return &n, nil
}

// fieldErrors — ошибки каталога как []FieldError (catalog пишет только FieldError; прочие — без поля).
func fieldErrors(errs []error) []FieldError {
	out := make([]FieldError, len(errs))
	for i, err := range errs {
		var fe FieldError
		if errors.As(err, &fe) {
			out[i] = fe
		} else {
			out[i] = FieldError{Message: err.Error()}
		}
	}
	return out
}

// CheckDefault — swap.default_model есть в развёрнутом каталоге (§5.5 п. 13 спецификации v2): имя запуска или имя
// варианта (§8.4 v3). nil — правило выполнено.
func CheckDefault(c *Config) *FieldError {
	if d := c.Swap.DefaultModel; d != "" {
		if _, _, ok := c.Resolve(d); !ok {
			return &FieldError{"swap.default_model", fmt.Sprintf("%q is not a key of models or a <model>-<profile> name", d)}
		}
	}
	return nil
}

// loadModels выбирает режим (§5.1 v2), читает документ моделей, собирает неявный рантайм (§5.4 v3) и строит каталог.
// n — узел models из locallm.yaml (Kind 0 — ключа нет); readModels читает models_file (перенос подставляет новый
// файл из памяти).
func loadModels(c *Config, n *yaml.Node, readModels func(string) ([]byte, error)) []error {
	var doc *ModelsDoc
	var errs []error
	prefix := ""
	if n.Kind == 0 {
		c.ModelsMode = ModeFile
		if !filepath.IsAbs(c.ModelsFile) {
			return nil // ошибку models_file уже дал validate
		}
		prefix = c.ModelsFile + ": "
		data, err := readModels(c.ModelsFile)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			doc = &ModelsDoc{Version: 1}
			c.ModelsETag = ETag(nil, false)
		case err != nil:
			return []error{fmt.Errorf("models_file %s: %w", c.ModelsFile, err)}
		default:
			c.ModelsETag = ETag(data, true)
			if doc, errs = ParseModels(data); errs != nil {
				return prefixErrors(prefix, errs)
			}
		}
	} else {
		c.ModelsMode = ModeLegacy
		if filepath.IsAbs(c.ModelsFile) {
			if _, err := os.Stat(c.ModelsFile); err == nil {
				c.Warnings = append(c.Warnings, fmt.Sprintf("models_file %s is not read: locallm.yaml still has models (legacy mode)", c.ModelsFile))
			}
		}
		if doc, errs = decodeModelsNode(n); errs != nil {
			return append(c.applyLegacy(), errs...)
		}
		if len(doc.Models) == 0 {
			return append(c.applyLegacy(), errors.New("models: at least one model is required"))
		}
		doc.Version = 1
	}
	v1 := doc.Version == 1
	var implicit *Runtime
	var serr []error // ошибки llama.server_exe: как в v2, вместе с ошибками каталога
	if v1 {
		lerrs := c.applyLegacy() // R6: вместе с ошибками каталога
		serr = append(serr, lerrs...)
		switch {
		case lerrs != nil:
		case c.Llama.ServerExe == "":
			if len(doc.Models) > 0 {
				serr = append(serr, errors.New("llama.server_exe: required"))
			}
		case checkFile(&serr, "llama.server_exe", c.Llama.ServerExe):
			implicit, doc.Implicit = implicitRuntime(c)
		}
	} else {
		for _, key := range c.legacyRuntimeKeys() {
			c.Warnings = append(c.Warnings, key+" is not used: runtimes are described in models.yaml (version 2)")
		}
	}
	b, cerrs := catalog(doc, v1, implicit, c.Llama.DefaultArgs, hostDirsWalk(c), fileStyle)
	if len(serr) > 0 || len(cerrs) > 0 {
		return append(serr, prefixErrors(prefix, cerrs)...)
	}
	c.ModelsDoc, c.DocVersion = doc, doc.Version
	c.Models, c.Runtimes, c.ModelWarnings, c.BiasLists = b.models, b.runtimes, b.modelWarnings, b.biasLists
	c.Warnings = append(c.Warnings, b.warnings...)
	if fe := CheckDefault(c); fe != nil {
		return []error{*fe}
	}
	return nil
}

// legacyRuntimeKeys — ключи locallm.yaml, которые документ версии 2 не использует (§5.4, K4), в порядке схемы.
func (c *Config) legacyRuntimeKeys() []string {
	var out []string
	if c.Llama.ServerExeSource != "" {
		out = append(out, "llama.server_exe")
	}
	if c.Llama.defaultArgsSet {
		out = append(out, "llama.default_args")
	}
	if c.ModelsDirsSource != nil {
		out = append(out, "models_dirs")
	}
	return out
}

// prefixErrors — ошибки файла моделей с его путём впереди (режим file).
func prefixErrors(prefix string, errs []error) []error {
	if prefix == "" {
		return errs
	}
	out := make([]error, len(errs))
	for i, err := range errs {
		out[i] = fmt.Errorf("%s%w", prefix, err)
	}
	return out
}
