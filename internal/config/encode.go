package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// modelsHeader — первые две строки models.yaml, который пишет панель (пример §5.1 спецификации v3).
const modelsHeader = "# models.yaml — рантаймы и модели locallm-host. Файл перезаписывает веб-панель, комментарии при этом не сохраняются.\n" +
	"# После ручной правки: панель → «Применить файл» или перезапуск хоста.\n"

var plainNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// EncodeModels — детерминированный текст models.yaml версии 2 (§5.7 v3): заголовок, version: 2, runtimes (у рантайма
// kind, dir, затем exe, models_dirs и default_args, если они отличаются от значений по умолчанию), models (у модели
// runtime, path, затем args, если не пуст, затем profiles и variants, если есть; вариант — одной строкой); пустые разделы — {}; списки — в одну строку.
// Неявный рантайм документа версии 1 (Implicit) пишется явно под именем llama, и модели без привязки привязываются
// к нему (§5.4). ParseModels(EncodeModels(d)) возвращает d документа версии 2 (пустые списки — nil).
func EncodeModels(doc *ModelsDoc) []byte {
	var b strings.Builder
	b.WriteString(modelsHeader)
	b.WriteString("version: 2\n")
	var runtimes []DocRuntime
	var models []DocModel
	implicit := ""
	if doc != nil {
		runtimes, models = doc.Runtimes, doc.Models
		if doc.Version == 1 && doc.Implicit != nil && len(runtimes) == 0 {
			runtimes = []DocRuntime{*doc.Implicit}
			implicit = doc.Implicit.ID
		}
	}
	if len(runtimes) == 0 {
		b.WriteString("runtimes: {}\n")
	} else {
		b.WriteString("runtimes:\n")
		for _, r := range runtimes {
			fmt.Fprintf(&b, "  %s:\n    kind: %s\n    dir: %s\n", encodeName(r.ID), encodeName(r.Kind), encodeString(r.Dir))
			if r.Exe != "" && r.Exe != kinds.LlamaExe {
				fmt.Fprintf(&b, "    exe: %s\n", encodeString(r.Exe))
			}
			if len(r.ModelsDirs) > 0 && !(r.Kind == KindStrata && len(r.ModelsDirs) == 1 && r.ModelsDirs[0] == r.Dir) {
				fmt.Fprintf(&b, "    models_dirs: %s\n", encodeList(r.ModelsDirs))
			}
			if r.DefaultArgs != nil && !slices.Equal(*r.DefaultArgs, defaultArgs) {
				fmt.Fprintf(&b, "    default_args: %s\n", encodeList(*r.DefaultArgs))
			}
		}
	}
	if len(models) == 0 {
		b.WriteString("models: {}\n")
		return []byte(b.String())
	}
	b.WriteString("models:\n")
	for _, m := range models {
		rt := m.Runtime
		if rt == "" {
			rt = implicit
		}
		fmt.Fprintf(&b, "  %s:\n    runtime: %s\n    path: %s\n", encodeName(m.ID), encodeName(rt), encodeString(m.Path))
		if len(m.Args) > 0 {
			fmt.Fprintf(&b, "    args: %s\n", encodeList(m.Args))
		}
		if len(m.Profiles) > 0 {
			b.WriteString("    profiles:\n")
			for _, p := range m.Profiles {
				fmt.Fprintf(&b, "      %s: %s\n", encodeName(p.Name), encodeList(p.Args))
			}
		}
		if len(m.Variants) > 0 { // вариант — одной строкой (§5.7)
			b.WriteString("    variants:\n")
			for _, v := range m.Variants {
				fmt.Fprintf(&b, "      %s: {logit_bias_file: %s}\n", encodeName(v.Name), encodeString(v.LogitBiasFile))
			}
		}
	}
	return []byte(b.String())
}

// encodeName — имя модели или профиля: без кавычек, если yaml.v3 прочитает его как строку (тег !!str), иначе в кавычках
// ('1.5', 'true').
func encodeName(s string) string {
	if plainNameRe.MatchString(s) && (&yaml.Node{Kind: yaml.ScalarNode, Value: s}).ShortTag() == "!!str" {
		return s
	}
	return encodeString(s)
}

// encodeString — строка в одинарных кавычках (' удваивается); строка, которую YAML в одинарных кавычках не сохранит
// (бывает только в ручных значениях, PV8), — в двойных кавычках с экранированием.
func encodeString(s string) string {
	if !needsEscape(s) {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02X`, r)
		case needsEscapeRune(r):
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// needsEscape — не UTF-8 (в двойных кавычках неверные байты станут U+FFFD) или есть символ, который yaml.v3 не примет
// как есть (управляющие, U+007F) или свернёт как перевод строки.
func needsEscape(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || needsEscapeRune(r) {
			return true
		}
	}
	return false
}

// needsEscapeRune — C1 (U+0080–U+009F, в том числе NEL), U+2028, U+2029, BOM U+FEFF, не-символы U+FFFE и U+FFFF.
func needsEscapeRune(r rune) bool {
	return (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || r == 0xfeff || r == 0xfffe || r == 0xffff
}

func encodeList(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = encodeString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
