package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// rewriteVariantBody переписывает верхний уровень JSON-тела запроса через вариант (§8.3 v3):
// удаляет все пары с ключом "logit_bias", при strata == true заменяет значение "model" строкой launch,
// добавляет "logit_bias": bias в конец и сохраняет остальные ключи и сырые значения в прежнем порядке.
// Пары обрабатываются потоком в итоговый буфер без промежуточных срезов.
func rewriteVariantBody(body []byte, launch string, strata bool, bias []byte) ([]byte, error) {
	var launchJSON []byte
	if strata {
		var err error
		launchJSON, err = marshalNoEscape(launch)
		if err != nil {
			return nil, err
		}
	}

	var buf bytes.Buffer
	buf.Grow(len(body) + len(bias) + 32)
	buf.WriteByte('{')
	wrote := false
	err := walkTopObject(body, func(rawKey []byte, key string, rawVal []byte) error {
		if key == "logit_bias" {
			return nil
		}
		if wrote {
			buf.WriteByte(',')
		}
		buf.Write(rawKey)
		buf.WriteByte(':')
		if strata && key == "model" {
			buf.Write(launchJSON)
		} else {
			buf.Write(rawVal)
		}
		wrote = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if wrote {
		buf.WriteByte(',')
	}
	buf.WriteString(`"logit_bias":`)
	buf.Write(bias)
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

var errNotJSONObject = errors.New("not a JSON object")

// walkTopObject проверяет JSON-объект и обходит пары верхнего уровня «сырой ключ, декодированный ключ, сырое значение»
// в порядке тела запроса без промежуточного хранения списка пар.
func walkTopObject(b []byte, fn func(rawKey []byte, key string, rawVal []byte) error) error {
	if !json.Valid(b) {
		return errNotJSONObject
	}
	i := skipJSONSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return errNotJSONObject
	}
	i++
	for {
		i = skipJSONSpace(b, i)
		if i >= len(b) {
			return errNotJSONObject
		}
		if b[i] == '}' {
			i = skipJSONSpace(b, i+1)
			if i != len(b) {
				return errNotJSONObject
			}
			return nil
		}
		kEnd, ok := scanJSONString(b, i)
		if !ok {
			return errNotJSONObject
		}
		rawKey := b[i:kEnd]
		var key string
		if err := json.Unmarshal(rawKey, &key); err != nil {
			return err
		}
		i = skipJSONSpace(b, kEnd)
		if i >= len(b) || b[i] != ':' {
			return errNotJSONObject
		}
		i = skipJSONSpace(b, i+1)
		vEnd, ok := scanJSONValue(b, i)
		if !ok {
			return errNotJSONObject
		}
		if err := fn(rawKey, key, b[i:vEnd]); err != nil {
			return err
		}
		i = skipJSONSpace(b, vEnd)
		if i >= len(b) {
			return errNotJSONObject
		}
		switch b[i] {
		case ',':
			i++
		case '}':
		default:
			return errNotJSONObject
		}
	}
}

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(b []byte, i int) (int, bool) {
	if i >= len(b) || b[i] != '"' {
		return 0, false
	}
	i++
	for i < len(b) {
		switch b[i] {
		case '\\':
			i += 2
		case '"':
			return i + 1, true
		default:
			i++
		}
	}
	return 0, false
}

func scanJSONValue(b []byte, i int) (int, bool) {
	if i >= len(b) {
		return 0, false
	}
	switch b[i] {
	case '"':
		return scanJSONString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				end, ok := scanJSONString(b, i)
				if !ok {
					return 0, false
				}
				i = end
			case '{', '[':
				depth++
				i++
			case '}', ']':
				depth--
				i++
				if depth == 0 {
					return i, true
				}
			default:
				i++
			}
		}
		return 0, false
	default:
		start := i
		for i < len(b) {
			switch b[i] {
			case ' ', '\t', '\r', '\n', ',', '}':
				return i, i > start
			default:
				i++
			}
		}
		return 0, false
	}
}

// rewritePropsQuery заменяет в строке запроса /props значение непустого параметра model именем запуска launch,
// сохраняя остальные параметры и их порядок (§8.3 v3).
func rewritePropsQuery(rawQuery, launch string) string {
	if rawQuery == "" || launch == "" {
		return rawQuery
	}
	parts := strings.Split(rawQuery, "&")
	changed := false
	for i, seg := range parts {
		k, val, hasEq := strings.Cut(seg, "=")
		if !hasEq || val == "" {
			continue
		}
		uk, err := url.QueryUnescape(k)
		if err != nil || uk != "model" {
			continue
		}
		parts[i] = k + "=" + url.QueryEscape(launch)
		changed = true
	}
	if !changed {
		return rawQuery
	}
	return strings.Join(parts, "&")
}
