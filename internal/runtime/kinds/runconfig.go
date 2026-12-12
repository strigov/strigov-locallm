// Package kinds — логика рантаймов, которая не запускает процессов и не пишет файлов (ПР1 плана v3): распознавание
// папки рантайма (§5.2), run-конфиг Strata и его ручные флаги, производный конфиг, отказы топологии и черновика (§6.3,
// §6.4), контекст и картинки (§6.6). Пакет листовой: импортирует только стандартную библиотеку; internal/config и
// internal/runtime импортируют его.
package kinds

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MaxRunConfigSize — предел размера run-конфига (§5.5 п. 19).
const MaxRunConfigSize = 1 << 20

// FieldError — нарушение п. 19 §5.5: поле и причина. Содержимого файла в тексте нет.
type FieldError struct {
	Field, Reason string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

// RunConfig — разобранный run-конфиг Strata. Ключи хранятся сырыми и в порядке файла: неизвестные ключи переходят в
// производный конфиг как есть (§6.3). Повтор ключа — как у json.loads сервера: значение последнего, место первого.
type RunConfig struct {
	Exe        string
	Args       []string
	Tokenizer  string
	ModelName  string
	ShapeTitle string

	keys []string
	raw  map[string]json.RawMessage
}

// ReadRunConfig читает run-конфиг по п. 19 §5.5: абсолютный путь существующего файла .json не больше 1 МиБ;
// JSON-объект с exe (строка), args (список строк) и tokenizer (строка).
func ReadRunConfig(path string) (*RunConfig, error) {
	if !filepath.IsAbs(path) {
		return nil, &FieldError{"path", "must be an absolute path"}
	}
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, &FieldError{"path", "file does not exist"}
	case err != nil:
		return nil, &FieldError{"path", "cannot read the file"}
	case !st.Mode().IsRegular():
		return nil, &FieldError{"path", "not a file"}
	case !strings.EqualFold(filepath.Ext(path), ".json"):
		return nil, &FieldError{"path", "must be a .json file"}
	case st.Size() > MaxRunConfigSize:
		return nil, &FieldError{"path", "file is larger than 1 MiB"}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &FieldError{"path", "cannot read the file"}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxRunConfigSize+1))
	if err != nil {
		return nil, &FieldError{"path", "cannot read the file"}
	}
	if len(data) > MaxRunConfigSize {
		return nil, &FieldError{"path", "file is larger than 1 MiB"}
	}
	return ParseRunConfig(data)
}

// ParseRunConfig разбирает текст run-конфига (BOM UTF-8 в начале допустим: сервер читает файл как utf-8-sig).
func ParseRunConfig(data []byte) (*RunConfig, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(data) { // encoding/json пропускает неверный UTF-8 в строках, а сервер читает файл строго как UTF-8
		return nil, &FieldError{"path", "not valid UTF-8"}
	}
	keys, raw, err := decodeObject(data)
	if err != nil {
		return nil, &FieldError{"path", "not a JSON object"}
	}
	rc := &RunConfig{keys: keys, raw: raw}
	if err := json.Unmarshal(raw["exe"], &rc.Exe); err != nil || !isString(raw["exe"]) {
		return nil, &FieldError{"exe", "required string"}
	}
	if !isStringList(raw["args"]) {
		return nil, &FieldError{"args", "required list of strings"}
	}
	_ = json.Unmarshal(raw["args"], &rc.Args)
	if rc.Args == nil {
		rc.Args = []string{}
	}
	if err := json.Unmarshal(raw["tokenizer"], &rc.Tokenizer); err != nil || !isString(raw["tokenizer"]) {
		return nil, &FieldError{"tokenizer", "required string"}
	}
	if v, ok := pyValue(raw["model_name"]); ok {
		rc.ModelName, _ = v.(string)
	}
	if v, ok := pyValue(raw["shape_title"]); ok {
		rc.ShapeTitle, _ = v.(string)
	}
	return rc, nil
}

// decodeObject разбирает JSON-объект верхнего уровня: ключи в порядке первого появления и сырые значения (последнее
// при повторе). После объекта допустимы только пробелы.
func decodeObject(data []byte) ([]string, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, nil, errors.New("not an object")
	}
	var keys []string
	raw := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, nil, errors.New("bad key")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		if _, seen := raw[key]; !seen {
			keys = append(keys, key)
		}
		raw[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, nil, errors.New("data after the object")
	}
	return keys, raw, nil
}

func isString(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '"'
}

func isStringList(raw json.RawMessage) bool {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false
	}
	for _, it := range items {
		if !isString(it) {
			return false
		}
	}
	return true
}

// pyValue — значение JSON, разобранное как у json.loads: nil, bool, json.Number, string, []any, map[string]any.
func pyValue(raw json.RawMessage) (any, bool) {
	if raw == nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

// pyStr — str(value) Python для значения JSON (числа — как записаны, кроме целых с дробной частью).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case json.Number:
		return string(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// pyTruthy — истинность значения JSON в Python.
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// pyInt — int(s) Python для строки: пробелы по краям, знак, цифры с одиночными "_" между ними.
func pyInt(s string) (int, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return 0, false
	}
	n := 0
	for _, c := range s {
		if c == '_' {
			continue
		}
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
		if n > 1<<31 {
			return 0, false
		}
	}
	if neg {
		n = -n
	}
	return n, true
}

// pyStrList — элементы списка JSON как str() Python; не список — nil, false.
func pyStrList(raw json.RawMessage) ([]string, bool) {
	v, ok := pyValue(raw)
	if !ok {
		return nil, false
	}
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, pyStr(it))
	}
	return out, true
}
