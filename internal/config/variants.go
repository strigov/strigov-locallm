package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Пределы вариантов (§5.1, §8.2 спецификации v3).
const (
	maxVariants      = 8
	maxBiasFileBytes = 8 << 20
	maxBiasPairs     = 400000
	maxTokenID       = 2147483647
)

// DocVariant — вариант запроса модели документа (§5.1, §8.1): имя и файл списка смещений (строка до раскрытия %VAR%).
type DocVariant struct {
	Name          string `json:"name"`
	LogitBiasFile string `json:"logit_bias_file"`
}

// Variant — вариант имени запуска (§4.3): имя для клиентов "<имя запуска>-<вариант>" и список смещений.
type Variant struct {
	Name     string // "ru"
	ID       string // имя для клиентов: "<имя запуска>-<вариант>"
	BiasFile string // путь файла списка после раскрытия %VAR%
	Bias     []byte // содержимое файла в компактном JSON; один срез на файл; nil — файл не читался (§5.5 п. 23)
	Entries  int    // число пар прочитанного списка (0, если Bias == nil)
}

// BiasList — прочитанный при сборке каталога файл списка смещений (строка журнала bias list loaded, §14).
type BiasList struct {
	File    string // путь, под которым файл прочитан впервые
	Entries int    // число пар
	Bytes   int    // размер компактного JSON в памяти
}

// OpenBiasFile открывает файл списка смещений для чтения (§8.2). Точка подмены для тестов (config и gateway): по ней
// проверяется, что файл из тела PUT не открывается до PV13. Хост её не меняет.
var OpenBiasFile = openBiasFile

// Тексты ошибок файла списка (§8.2): номер пары и причина, без содержимого файла и без пути.
const (
	msgBiasRead    = "cannot read the file"
	msgBiasSize    = "file is larger than 8 MiB"
	msgBiasNotList = "must be a JSON list of [token_id, bias] pairs"
)

var tokenIDRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})$`)

// readBiasList читает и проверяет файл списка смещений (§8.2): не больше 8 МиБ, JSON-список пар [token_id, bias],
// token_id — целое 0…2 147 483 647 без повторов, bias — false или число −100…100, пар не больше 400 000. Возвращает
// компактный JSON и число пар.
func readBiasList(path string) ([]byte, int, error) {
	f, err := OpenBiasFile(path)
	if err != nil {
		return nil, 0, errors.New(msgBiasRead)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBiasFileBytes+1))
	if err != nil {
		return nil, 0, errors.New(msgBiasRead)
	}
	if len(data) > maxBiasFileBytes {
		return nil, 0, errors.New(msgBiasSize)
	}
	return parseBiasList(data)
}

// parseBiasList — проверка §8.2 по байтам файла; тексты ошибок без значений. Пары разбираются потоком: предел 400 000
// проверяется по ходу, без материализации всего списка; компактный результат — отдельный срез ровно по размеру.
func parseBiasList(data []byte) ([]byte, int, error) {
	notList := errors.New(msgBiasNotList)
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, 0, notList
	}
	seen := map[int64]struct{}{}
	k := 0
	for ; dec.More(); k++ {
		if k == maxBiasPairs {
			return nil, 0, fmt.Errorf("at most %d pairs", maxBiasPairs)
		}
		var e json.RawMessage
		if err := dec.Decode(&e); err != nil {
			return nil, 0, notList
		}
		var pair []json.RawMessage
		if err := json.Unmarshal(e, &pair); err != nil || len(pair) != 2 {
			return nil, 0, fmt.Errorf("entry %d must be a pair [token_id, bias]", k)
		}
		tok := string(bytes.TrimSpace(pair[0]))
		id, err := strconv.ParseInt(tok, 10, 64)
		if !tokenIDRe.MatchString(tok) || err != nil || id > maxTokenID {
			return nil, 0, fmt.Errorf("entry %d: token_id must be an integer from 0 to %d", k, maxTokenID)
		}
		if _, dup := seen[id]; dup {
			return nil, 0, fmt.Errorf("entry %d: token_id is repeated", k)
		}
		seen[id] = struct{}{}
		if !validBias(bytes.TrimSpace(pair[1])) {
			return nil, 0, fmt.Errorf("entry %d: bias must be false or a number from -100 to 100", k)
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim(']') {
		return nil, 0, notList
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, 0, notList
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return nil, 0, notList
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, k, nil
}

// jsonNumberRe — число JSON: знак, целая часть, дробная часть, порядок.
var jsonNumberRe = regexp.MustCompile(`^(-?)(0|[1-9][0-9]*)(?:\.([0-9]+))?(?:[eE]([+-]?[0-9]+))?$`)

// validBias — false или JSON-число от −100 до 100 включительно. Сравнение точное, по десятичной записи (без
// округления до float64): значение = цифры × 10^порядок.
func validBias(b []byte) bool {
	if string(b) == "false" {
		return true
	}
	m := jsonNumberRe.FindSubmatch(b)
	if m == nil {
		return false
	}
	digits := strings.TrimLeft(string(m[2])+string(m[3]), "0")
	if digits == "" {
		return true // ноль
	}
	exp := -len(m[3])
	if len(m[4]) > 0 {
		e, err := strconv.Atoi(string(m[4]))
		if err != nil { // порядок вне int: положительный — число больше 100, отрицательный — меньше 1 по модулю
			return m[4][0] == '-'
		}
		if e > 1<<20 || e < -1<<20 {
			return e < 0
		}
		exp += e
	}
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed)
	// |значение| ∈ [10^(L-1+exp), 10^(L+exp)), L — число значащих цифр.
	switch mag := len(trimmed) + exp; {
	case mag < 3:
		return true
	case mag == 3:
		return trimmed == "1" // ровно 100
	default:
		return false
	}
}

// biasCache — прочитанные за одну сборку каталога файлы: один файл — один срез (§8.2). Ключ — канонический путь.
type biasCache struct {
	entries map[string]biasEntry
	lists   []BiasList
}

type biasEntry struct {
	bias []byte
	n    int
	err  error
}

// read — список файла path (уже раскрытого): из кэша или с диска.
func (bc *biasCache) read(path string) ([]byte, int, error) {
	key, err := canonicalPath(path)
	if err != nil {
		key = filepath.Clean(path)
	}
	if e, ok := bc.entries[key]; ok {
		return e.bias, e.n, e.err
	}
	bias, n, err := readBiasList(path)
	if bc.entries == nil {
		bc.entries = map[string]biasEntry{}
	}
	bc.entries[key] = biasEntry{bias, n, err}
	if err == nil {
		bc.lists = append(bc.lists, BiasList{File: path, Entries: n, Bytes: len(bias)})
	}
	return bias, n, err
}

// variantName — поле имени варианта: "models.<id>.variants.<имя>" или "models[i].variants[j].name".
func (s fieldStyle) variantName(i int, m DocModel, j int, v DocVariant) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d].variants[%d].name", i, j)
	}
	return "models." + m.ID + ".variants." + v.Name
}

// variantFile — поле файла варианта: "models.<id>.variants.<имя>.logit_bias_file" или
// "models[i].variants[j].logit_bias_file".
func (s fieldStyle) variantFile(i int, m DocModel, j int, v DocVariant) string {
	if s == apiStyle {
		return fmt.Sprintf("models[%d].variants[%d].logit_bias_file", i, j)
	}
	return "models." + m.ID + ".variants." + v.Name + ".logit_bias_file"
}

// checkVariantNames — имена вариантов модели (§8.1): правило имени профиля (предел 8 проверяет catalogLimits).
func checkVariantNames(errs *[]error, i int, dm DocModel, style fieldStyle) {
	for j, v := range dm.Variants {
		if !profileNameRe.MatchString(v.Name) {
			*errs = append(*errs, FieldError{style.variantName(i, dm, j, v), fmt.Sprintf("invalid variant name (must match %s)", profileNameRe)})
		}
	}
}

// claimVariants — имена для клиентов вариантов имени запуска launch (§8.1): длина по правилу имени модели и
// уникальность во всём каталоге; длина проверяется один раз на вариант (long — уже названные).
func claimVariants(errs *[]error, claim func(name, field string), long map[int]bool, i int, dm DocModel, launch string, style fieldStyle) {
	for j, v := range dm.Variants {
		field := style.variantName(i, dm, j, v)
		name := launch + "-" + v.Name
		if profileNameRe.MatchString(v.Name) && len(name) > 64 && !long[j] {
			long[j] = true
			*errs = append(*errs, FieldError{field, fmt.Sprintf("client name %q is longer than 64 characters", name)})
		}
		claim(name, field)
	}
}

// buildVariants — варианты модели для каждого её имени запуска ms (§8.1, §8.2). Файлы читаются, только если read
// (рантайм доступен или это литерал без рантайма); иначе Bias == nil (§5.5 п. 23).
func buildVariants(errs *[]error, bc *biasCache, ms []Model, i int, dm DocModel, read bool, hostDirs []hostDir, style fieldStyle) {
	if len(dm.Variants) == 0 {
		return
	}
	files := make([]string, len(dm.Variants))
	bias := make([][]byte, len(dm.Variants))
	entries := make([]int, len(dm.Variants))
	for j, v := range dm.Variants {
		field := style.variantFile(i, dm, j, v)
		if !read { // §5.5 п. 23: у недоступного рантайма файл не читается; не раскрылся — остаётся как записан
			if p, err := expand(v.LogitBiasFile); err == nil {
				files[j] = p
				if hostDirSource(p, hostDirs) { // §6.2: местоположение проверяется и у недоступного рантайма
					*errs = append(*errs, FieldError{field, MsgHostDirFile})
				}
			} else {
				files[j] = v.LogitBiasFile
			}
			continue
		}
		if v.LogitBiasFile == "" {
			*errs = append(*errs, FieldError{field, "required"})
			continue
		}
		n := len(*errs)
		files[j] = expandField(errs, field, v.LogitBiasFile)
		if len(*errs) > n {
			continue
		}
		if hostDirSource(files[j], hostDirs) { // §6.2: у модели любого вида; Q22 — и по второму имени файла
			*errs = append(*errs, FieldError{field, MsgHostDirFile})
			continue
		}
		b, n, err := bc.read(files[j])
		if err != nil {
			*errs = append(*errs, FieldError{field, err.Error()})
			continue
		}
		bias[j], entries[j] = b, n
	}
	for k := range ms {
		vs := make([]Variant, len(dm.Variants))
		for j, v := range dm.Variants {
			vs[j] = Variant{Name: v.Name, ID: ms[k].ID + "-" + v.Name, BiasFile: files[j], Bias: bias[j], Entries: entries[j]}
		}
		ms[k].Variants = vs
		ms[k].BiasFiles = slices.Clone(files)
	}
}

// clientNames — число имён для клиентов модели документа: имена запуска и их варианты (п. 24).
func clientNames(m DocModel) int {
	return (1 + len(m.Profiles)) * (1 + len(m.Variants))
}

// decodeVariants — variants: имя → {logit_bias_file} (§5.1) в порядке файла; пустая карта и null — nil.
func decodeVariants(errs *[]error, id string, n *yaml.Node) []DocVariant {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		*errs = append(*errs, fmt.Errorf("models.%s.variants (line %d): must be a mapping of variant name to settings", id, n.Line))
		return nil
	}
	var out []DocVariant
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		f := "models." + id + ".variants." + k.Value
		if seen[k.Value] {
			*errs = append(*errs, fmt.Errorf("%s (line %d): duplicate variant name", f, k.Line))
			continue
		}
		seen[k.Value] = true
		dv := DocVariant{Name: k.Value}
		if v.Kind != yaml.MappingNode {
			*errs = append(*errs, fmt.Errorf("%s (line %d): must be a mapping with logit_bias_file", f, v.Line))
			out = append(out, dv)
			continue
		}
		keys := map[string]bool{}
		for j := 0; j+1 < len(v.Content); j += 2 {
			fk, fv := v.Content[j], v.Content[j+1]
			if keys[fk.Value] {
				*errs = append(*errs, fmt.Errorf("%s (line %d): duplicate key %q", f, fk.Line, fk.Value))
				continue
			}
			keys[fk.Value] = true
			if fk.Value == "logit_bias_file" {
				decodeString(errs, f+".logit_bias_file", fv, &dv.LogitBiasFile)
			} else {
				*errs = append(*errs, fmt.Errorf("%s (line %d): unknown key %q", f, fk.Line, fk.Value))
			}
		}
		out = append(out, dv)
	}
	return out
}

// Resolve — имя запуска или имя варианта (§4.3, §8.3): имя запуска — (m, nil, true); вариант — его имя запуска и
// копия варианта.
func (c *Config) Resolve(name string) (Model, *Variant, bool) {
	for _, m := range c.Models {
		if m.ID == name {
			return m, nil, true
		}
		for _, v := range m.Variants {
			if v.ID == name {
				return m, &v, true
			}
		}
	}
	return Model{}, nil, false
}

// ClientIDs — имена запуска и варианты в порядке каталога (§8.1): имя запуска, затем его варианты.
func (c *Config) ClientIDs() []string {
	var out []string
	for _, m := range c.Models {
		out = append(out, m.ID)
		for _, v := range m.Variants {
			out = append(out, v.ID)
		}
	}
	return out
}
