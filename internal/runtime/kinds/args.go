package kinds

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Ручные флаги и основа аргументов Strata (§6.4). Функции groups, capture и merge повторяют по тексту
// terminal\current\strata_control\user_args.py установки Terminal 0.1.75.2 (в 0.1.75.0 файл тот же), а SplitJoined —
// split_joined_args из terminal\current\serve\server_parts\http_api.py:418 (0.1.75.2; в 0.1.75.0 — строка 414).
// Слияние (Merge) намеренно отличается от merge установки нормализацией имён (§6.4 п. 3–4).

// pySpace — символы, которые Python считает пробельными (str.isspace, \s и str.strip в шаблонах str): кроме ASCII это
// \x1c–\x1f, U+0085, неразрывный пробел U+00A0 (приходит из форматированного текста) и пробелы Unicode.
const pySpace = `\t\n\x0b\f\r\x1c-\x1f \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

var (
	joinedRe = regexp.MustCompile(`^(--[A-Za-z0-9][A-Za-z0-9-]*)(?:[` + pySpace + `]+|=)([^` + pySpace + `].*)$`)
	spaceRe  = regexp.MustCompile(`[=` + pySpace + `]`)
	flagRe   = regexp.MustCompile(`^--[A-Za-z0-9][A-Za-z0-9-]*$`)
)

// parallelFlags — флаги параллельности: их группы хост удаляет из основы (§6.3), в переопределениях — ошибка (§5.5 п. 20).
var parallelFlags = []string{"--batch", "--slots", "--batch-groups", "--parallel"}

// pyMatch — re.match Python с якорем $: он совпадает и перед одним завершающим переводом строки.
func pyMatch(re *regexp.Regexp, s string) []string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m
	}
	if t, ok := strings.CutSuffix(s, "\n"); ok {
		return re.FindStringSubmatch(t)
	}
	return nil
}

// SplitJoined — split_joined_args: элемент, который начинается с флага --[A-Za-z0-9][A-Za-z0-9-]*, за которым пробелы
// или "=" и значение, делится на флаг и значение (значение без пробелов по краям). Элемент на месте значения
// предыдущего флага (предыдущий элемент — голый флаг) не трогается.
func SplitJoined(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		m := pyMatch(joinedRe, a)
		inValuePlace := len(out) > 0 && pyMatch(flagRe, out[len(out)-1]) != nil
		if m == nil || inValuePlace {
			out = append(out, a)
			continue
		}
		out = append(out, m[1], pyStrip(m[2]))
	}
	return out
}

func isPySpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || (r >= 0x1c && r <= 0x1f) || r == ' ' || r == 0x85 ||
		r == 0xa0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000
}

// pyStrip — str.strip() Python.
func pyStrip(s string) string { return strings.TrimFunc(s, isPySpace) }

// groups — groups() установки: элемент, который начинается с "--", или первый элемент открывает группу.
func groups(args []string) [][]string {
	var out [][]string
	for _, a := range args {
		if strings.HasPrefix(a, "--") || len(out) == 0 {
			out = append(out, []string{a})
		} else {
			out[len(out)-1] = append(out[len(out)-1], a)
		}
	}
	return out
}

func flat(gs [][]string) []string {
	out := []string{}
	for _, g := range gs {
		out = append(out, g...)
	}
	return out
}

// flagOf — flag_of() установки: первый элемент группы, если он флаг, иначе "".
func flagOf(g []string) string {
	if len(g) > 0 && strings.HasPrefix(g[0], "--") {
		return g[0]
	}
	return ""
}

// byFlag — _by_flag(): группы по флагу в порядке первого появления флага.
type byFlag struct {
	order []string
	m     map[string][][]string
}

func newByFlag(gs [][]string) *byFlag {
	b := &byFlag{m: map[string][][]string{}}
	for _, g := range gs {
		b.set(flagOf(g), append(b.m[flagOf(g)], g))
	}
	return b
}

func (b *byFlag) set(flag string, gs [][]string) {
	if _, ok := b.m[flag]; !ok {
		b.order = append(b.order, flag)
	}
	b.m[flag] = gs
}

func (b *byFlag) del(flag string) {
	delete(b.m, flag)
	for i, f := range b.order {
		if f == flag {
			b.order = append(b.order[:i], b.order[i+1:]...)
			return
		}
	}
}

func sameGroups(a, b [][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// Capture — capture(cfg) без skip, как его вызывает engine_args: группы user_args; группа args, отличная от
// одноимённой группы args_written, заменяет группу user_args с тем же флагом; флаг из args_written, убранный из args,
// из ручных удаляется. hasWritten == false (ключа нет или не список) — ручные только из user_args. args — уже
// разбитый SplitJoined список, user и written — как в файле.
func Capture(args, user, written []string, hasWritten bool) []string {
	mine := newByFlag(groups(user))
	if hasWritten {
		cur, was := newByFlag(groups(args)), newByFlag(groups(written))
		for _, flag := range cur.order {
			gs := cur.m[flag]
			if wgs, ok := was.m[flag]; flag != "" && (!ok || !sameGroups(wgs, gs)) {
				mine.set(flag, gs) // добавлен или изменён вручную
			}
		}
		for _, flag := range append([]string(nil), mine.order...) {
			_, inWas := was.m[flag]
			_, inCur := cur.m[flag]
			if inWas && !inCur {
				mine.del(flag) // убран из args вручную
			}
		}
	}
	var out [][]string
	for _, flag := range mine.order {
		out = append(out, mine.m[flag]...)
	}
	return flat(out)
}

// Merge — слияние ручных флагов с основой с нормализацией имён (§6.4 п. 3–4): ручные группы приводятся к раздельной
// форме SplitJoined, из args удаляются все группы с их именами (первый элемент группы), ручные дописываются в конец.
// merge установки сравнивает имена до разбиения и при --kv fp16 и --kv=int8 оставил бы обе группы; здесь — одна.
func Merge(args, mine []string) []string {
	ug := groups(SplitJoined(mine))
	names := map[string]bool{}
	for _, g := range ug {
		if f := flagOf(g); f != "" {
			names[f] = true
		}
	}
	var kept [][]string
	for _, g := range groups(args) {
		if !names[flagOf(g)] {
			kept = append(kept, g)
		}
	}
	return flat(append(kept, ug...))
}

// flagName — имя флага элемента: часть до "=" или пробела ("--batch=4" → "--batch"); не флаг — "".
func flagName(a string) string {
	if !strings.HasPrefix(a, "--") {
		return ""
	}
	if loc := spaceRe.FindStringIndex(a); loc != nil {
		return a[:loc[0]]
	}
	return a
}

func isOneOf(s string, list []string) bool { return slices.Contains(list, s) }

// Base — основа аргументов производного конфига по шагам 1–5 §6.4 и имена удалённых групп флагов (dropped):
// 1) args разбивается SplitJoined (user_args и args_written — как в файле); 2) ручные — Capture; 3–4) Merge, если
// ручные есть; 5) удаляются группы --batch, --slots, --batch-groups, --parallel (по имени и в записи одним элементом).
func Base(rc *RunConfig) (args []string, dropped []string) {
	args = SplitJoined(rc.Args)
	user, _ := pyStrList(rc.raw["user_args"])
	written, hasWritten := pyStrList(rc.raw["args_written"])
	if mine := Capture(args, user, written, hasWritten); len(mine) > 0 {
		args = Merge(args, mine)
	}
	var kept [][]string
	for _, g := range groups(args) {
		if name := flagName(g[0]); isOneOf(name, parallelFlags) {
			if !isOneOf(name, dropped) {
				dropped = append(dropped, name)
			}
			continue
		}
		kept = append(kept, g)
	}
	return flat(kept), dropped
}

// ParseOverrides делит args модели или профиля на группы (§6.4). Первый элемент должен открывать группу. Элемент, в
// котором флаг и значение записаны вместе, флаги параллельности и многокарточного режима — ошибка (§5.5 п. 20).
func ParseOverrides(list []string) ([][]string, error) {
	if len(list) > 0 && !strings.HasPrefix(list[0], "--") {
		return nil, fmt.Errorf("engine flag overrides must start with a flag (--name)")
	}
	gs := groups(list)
	at := 0 // номер первого элемента группы в list
	for _, g := range gs {
		if name := flagName(g[0]); name != g[0] {
			// Имя флага не печатается: после раскрытия %VAR% в нём может быть секрет (Q5); только номер элемента.
			return nil, fmt.Errorf("element %d: write the flag and its value as separate elements", at)
		}
		at += len(g)
		if isOneOf(g[0], parallelFlags) {
			return nil, fmt.Errorf("%s: parallelism is set by locallm-host", g[0])
		}
		if isOneOf(g[0], multiCardFlags) {
			return nil, fmt.Errorf("%s: locallm-host runs one GPU", g[0])
		}
	}
	return gs, nil
}

// applyOverrides — применение групп (модели, затем профиля): из основы удаляются все группы с тем же флагом, группа
// дописывается в конец. overridden — имена флагов в порядке первого появления.
func applyOverrides(base []string, sets ...[][]string) (args, overridden []string) {
	cur := groups(base)
	for _, set := range sets {
		for _, g := range set {
			var kept [][]string
			for _, b := range cur {
				if flagOf(b) != g[0] {
					kept = append(kept, b)
				}
			}
			cur = append(kept, g)
			if !isOneOf(g[0], overridden) {
				overridden = append(overridden, g[0])
			}
		}
	}
	return flat(cur), overridden
}
