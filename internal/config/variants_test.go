//go:build windows

package config

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// writeFile пишет файл (и каталоги до него).
func writeFile(t *testing.T, p, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// countOpens подменяет OpenBiasFile: считает открытые пути и открывает файл как обычно.
func countOpens(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	prev := OpenBiasFile
	OpenBiasFile = func(p string) (io.ReadCloser, error) {
		opened = append(opened, p)
		return prev(p)
	}
	t.Cleanup(func() { OpenBiasFile = prev })
	return &opened
}

// qwen4Doc — документ §5.1 с моделью qwen4 рантайма strata-q4 (папка %LOCALLM_TEST_DIR%\Strata-Q4).
const qwen4Doc = `version: 2
runtimes:
  strata-q4:
    kind: strata
    dir: '%LOCALLM_TEST_DIR%\Strata-Q4'
models:
  qwen4:
    runtime: strata-q4
    path: '%LOCALLM_TEST_DIR%\Strata-Q4\install\strata-qwen4-35b-a3b-ud-q4_k_xl.json'
    args: ['--max-context', '262144']
    profiles:
      128k: ['--max-context', '131072']
      400k: ['--max-context', '409600']
    variants:
      ru-soft: {logit_bias_file: '%LOCALLM_TEST_DIR%\Strata-Q4\russian\bias-soft-cyrillic.json'}
      ru: {logit_bias_file: '%LOCALLM_TEST_DIR%\Strata-Q4\russian\ban-cjk.json'}
`

var qwen4Names = []string{"qwen4", "qwen4-ru-soft", "qwen4-ru", "qwen4-128k", "qwen4-128k-ru-soft", "qwen4-128k-ru",
	"qwen4-400k", "qwen4-400k-ru-soft", "qwen4-400k-ru"}

// K6 §15.2, AC11, AC12: папка рантайма удалена вместе со списками — каталог без ошибок, девять имён Qwen4, Bias == nil,
// RT.Available == false; повтор имени варианта — ошибка; папка возвращена — оба списка прочитаны.
func TestK6UnavailableRuntimeVariants(t *testing.T) {
	dir := testEnv(t)
	opened := countOpens(t)
	cfgPath := filepath.Join(t.TempDir(), "locallm.yaml")
	modelsPath := writeFile(t, filepath.Join(filepath.Dir(cfgPath), "models.yaml"), qwen4Doc)
	writeFile(t, cfgPath, "")
	c, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	check := func(c *Config) {
		t.Helper()
		if !reflect.DeepEqual(c.ClientIDs(), qwen4Names) {
			t.Fatalf("client ids %q", c.ClientIDs())
		}
		if !reflect.DeepEqual(c.ModelIDs(), []string{"qwen4", "qwen4-128k", "qwen4-400k"}) {
			t.Fatalf("launch names %q", c.ModelIDs())
		}
		for _, m := range c.Models {
			if m.RT.Available || len(m.Variants) != 2 {
				t.Fatalf("%s: %+v", m.ID, m)
			}
			for _, v := range m.Variants {
				if v.Bias != nil {
					t.Fatalf("%s: bias read", v.ID)
				}
			}
		}
		if len(c.BiasLists) != 0 {
			t.Fatalf("bias lists %+v", c.BiasLists)
		}
	}
	check(c)
	data, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	n, errs := c.WithModelsFile(data, true) // «Применить файл»
	if errs != nil {
		t.Fatal(errs)
	}
	check(n)
	if len(*opened) != 0 {
		t.Fatalf("files opened: %q", *opened)
	}
	// Повтор имени варианта у модели недоступного рантайма — ошибка (файл и тело PUT).
	dup := strings.Replace(qwen4Doc, "      ru: {", "      ru-soft: {", 1)
	if _, errs := c.WithModelsFile([]byte(dup), true); errs == nil || !strings.Contains(fmt.Sprint(errs), `duplicate variant name`) {
		t.Fatalf("duplicate in file: %v", errs)
	}
	body := n.ModelsDoc.clone()
	body.Version, body.RuntimesSet = 0, true
	body.Models[0].Variants[1].Name = "ru-soft"
	if _, errs := c.WithModels(body); errs == nil || !strings.Contains(fmt.Sprint(errs), `name "qwen4-ru-soft" is already used by models[0].variants[0].name`) {
		t.Fatalf("duplicate in body: %v", errs)
	}
	// Папка вернулась: следующая сборка читает оба списка.
	fakeStrataDir(t, filepath.Join(dir, "Strata-Q4"))
	runConfig(t, filepath.Join(dir, "Strata-Q4", "install", "strata-qwen4-35b-a3b-ud-q4_k_xl.json"), []string{"--max-context", "262144"}, false)
	soft := writeFile(t, filepath.Join(dir, "Strata-Q4", "russian", "bias-soft-cyrillic.json"), "[[1, -5], [2, -5.5]]")
	ban := writeFile(t, filepath.Join(dir, "Strata-Q4", "russian", "ban-cjk.json"), "[[7, false]]")
	r, errs := c.WithModelsFile(data, true)
	if errs != nil {
		t.Fatal(errs)
	}
	if !reflect.DeepEqual(r.ClientIDs(), qwen4Names) {
		t.Fatalf("client ids %q", r.ClientIDs())
	}
	for _, m := range r.Models {
		if !m.RT.Available || len(m.Variants) != 2 || string(m.Variants[0].Bias) != "[[1,-5],[2,-5.5]]" || string(m.Variants[1].Bias) != "[[7,false]]" ||
			m.Variants[0].BiasFile != soft || m.Variants[1].BiasFile != ban {
			t.Fatalf("%s: %+v", m.ID, m)
		}
	}
	want := []BiasList{{File: soft, Entries: 2, Bytes: len("[[1,-5],[2,-5.5]]")}, {File: ban, Entries: 1, Bytes: len("[[7,false]]")}}
	if !reflect.DeepEqual(r.BiasLists, want) {
		t.Fatalf("bias lists %+v", r.BiasLists)
	}
	if !reflect.DeepEqual(*opened, []string{soft, ban}) {
		t.Fatalf("opened %q", *opened)
	}
}

// v2Llama — документ версии 2 с рантаймом llama (папка %LOCALLM_TEST_DIR%) и моделями text.
func v2Llama(text string) string {
	return "version: 2\nruntimes:\n  l:\n    kind: llama\n    dir: '%LOCALLM_TEST_DIR%'\nmodels:\n" + text
}

// K10 §15.2: имена вариантов, порядок каталога, Resolve, совпадения имён, пределы 8 и 512; правило S13 («принимает»):
// варианты у модели llama разрешены.
func TestK10Variants(t *testing.T) {
	dir := testEnv(t)
	ru := writeFile(t, filepath.Join(dir, "ru.json"), "[[1,false]]")
	soft := writeFile(t, filepath.Join(dir, "soft.json"), "[[2,-1]]")
	c, err := loadWith(t, "", v2Llama("  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    profiles:\n      p: ['-c', '8192']\n"+
		"    variants:\n      soft: {logit_bias_file: '%LOCALLM_TEST_DIR%\\soft.json'}\n      ru: {logit_bias_file: '%LOCALLM_TEST_DIR%\\ru.json'}\n"+
		"  g:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\MODEL2.GGUF'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.ModelIDs(), []string{"m", "m-p", "g"}) {
		t.Fatalf("launch names %q", c.ModelIDs())
	}
	if want := []string{"m", "m-soft", "m-ru", "m-p", "m-p-soft", "m-p-ru", "g"}; !reflect.DeepEqual(c.ClientIDs(), want) {
		t.Fatalf("client ids %q", c.ClientIDs())
	}
	mp, _ := c.Model("m-p")
	if mp.RT.Kind != KindLlama || !reflect.DeepEqual(mp.Variants, []Variant{
		{Name: "soft", ID: "m-p-soft", BiasFile: soft, Bias: []byte("[[2,-1]]"), Entries: 1},
		{Name: "ru", ID: "m-p-ru", BiasFile: ru, Bias: []byte("[[1,false]]"), Entries: 1}}) {
		t.Fatalf("m-p variants %+v", mp.Variants)
	}
	if g, _ := c.Model("g"); g.Variants != nil {
		t.Fatalf("g variants %+v", g.Variants)
	}
	for _, tc := range []struct{ name, launch, variant string }{
		{"m", "m", ""}, {"m-ru", "m", "ru"}, {"m-p", "m-p", ""}, {"m-p-soft", "m-p", "soft"}, {"g", "g", ""},
	} {
		m, v, ok := c.Resolve(tc.name)
		if !ok || m.ID != tc.launch || (v == nil) != (tc.variant == "") || (v != nil && (v.Name != tc.variant || v.ID != tc.name)) {
			t.Errorf("Resolve(%s) = %s %+v %v", tc.name, m.ID, v, ok)
		}
	}
	for _, name := range []string{"x", "M-RU", "m-", "g-ru", "m-p-p"} {
		if _, _, ok := c.Resolve(name); ok {
			t.Errorf("Resolve(%s) found", name)
		}
	}
	// CheckDefault принимает имя варианта (§8.4).
	for name, ok := range map[string]bool{"m-p-ru": true, "m-ru": true, "g-ru": false, "m-xx": false} {
		n := *c
		n.Swap.DefaultModel = name
		if fe := CheckDefault(&n); (fe == nil) != ok {
			t.Errorf("CheckDefault(%s) = %v", name, fe)
		}
	}
	// Ошибки имён и пределов в документе API.
	l := DocRuntime{ID: "l", Kind: "llama", Dir: dir}
	mk := func(id string, profiles []string, variants ...DocVariant) DocModel {
		m := DocModel{ID: id, Runtime: "l", Path: filepath.Join(dir, "model.gguf"), Variants: variants}
		for _, p := range profiles {
			m.Profiles = append(m.Profiles, DocProfile{Name: p})
		}
		return m
	}
	v := func(name string) DocVariant { return DocVariant{Name: name, LogitBiasFile: ru} }
	many := func(n int) []DocVariant {
		var out []DocVariant
		for i := range n {
			out = append(out, v(fmt.Sprintf("v%d", i)))
		}
		return out
	}
	var profiles32 []string
	for i := range 32 {
		profiles32 = append(profiles32, fmt.Sprintf("p%d", i))
	}
	for _, tc := range []struct {
		name   string
		models []DocModel
		want   []FieldError
	}{
		{"variant and model", []DocModel{mk("m", nil, v("ru")), mk("m-ru", nil)},
			[]FieldError{{"models[1].id", `name "m-ru" is already used by models[0].variants[0].name`}}},
		{"model and variant", []DocModel{mk("m-ru", nil), mk("m", nil, v("ru"))},
			[]FieldError{{"models[1].variants[0].name", `name "m-ru" is already used by models[0].id`}}},
		{"variant and profile", []DocModel{mk("m", []string{"ru"}, v("ru"))},
			[]FieldError{{"models[0].profiles[0].name", `name "m-ru" is already used by models[0].variants[0].name`}}},
		{"variant of a profile and profile", []DocModel{mk("m", []string{"a", "a-ru"}, v("ru"))},
			[]FieldError{{"models[0].profiles[1].name", `name "m-a-ru" is already used by models[0].variants[0].name`}}},
		{"same variant twice", []DocModel{mk("m", nil, v("ru"), v("ru"))},
			[]FieldError{{"models[0].variants[1].name", `name "m-ru" is already used by models[0].variants[0].name`}}},
		{"bad name", []DocModel{mk("m", nil, v("-ru"))},
			[]FieldError{{"models[0].variants[0].name", "invalid variant name (must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$)"}}},
		{"long client name", []DocModel{mk(strings.Repeat("a", 60), nil, v("ru-ru"))},
			[]FieldError{{"models[0].variants[0].name", fmt.Sprintf("client name %q is longer than 64 characters", strings.Repeat("a", 60)+"-ru-ru")}}},
		{"no file", []DocModel{mk("m", nil, DocVariant{Name: "ru"})},
			[]FieldError{{"models[0].variants[0].logit_bias_file", "required"}}},
		{"nine variants", []DocModel{mk("m", nil, many(9)...)},
			[]FieldError{{"models[0].variants", "at most 8 variants"}}},
		{"513 names", []DocModel{mk("a", profiles32, many(8)...), mk("b", profiles32, many(6)...)},
			[]FieldError{{"models", "at most 512 client names (models, profiles and variants together)"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{l}, Models: tc.models}
			if _, errs := c.WithModels(doc); !reflect.DeepEqual(errs, tc.want) {
				t.Fatalf("errs %+v\nwant %+v", errs, tc.want)
			}
		})
	}
	// 512 имён ровно — не ошибка (33·9 + 33·7 = 528 > 512, 33·9 + 33·6 + 17 = 512).
	doc := &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{l}, Models: []DocModel{mk("a", profiles32, many(8)...),
		mk("b", profiles32, many(5)...), mk("c", profiles32[:16])}}
	if _, errs := c.WithModels(doc); errs != nil {
		t.Fatalf("512 names: %v", errs)
	}
	// Пределы — и до диска (CheckLimits, шаг 3 PUT).
	if errs := CheckLimits(&ModelsDoc{Models: []DocModel{mk("m", nil, many(9)...)}}); !reflect.DeepEqual(errs, []FieldError{{"models[0].variants", "at most 8 variants"}}) {
		t.Fatalf("CheckLimits 9: %v", errs)
	}
	if errs := CheckLimits(&ModelsDoc{Models: []DocModel{mk("a", profiles32, many(8)...), mk("b", profiles32, many(6)...)}}); !reflect.DeepEqual(errs,
		[]FieldError{{"models", "at most 512 client names (models, profiles and variants together)"}}) {
		t.Fatalf("CheckLimits 513: %v", errs)
	}
	if errs := CheckLimits(&ModelsDoc{Models: []DocModel{mk("m", nil, DocVariant{Name: "ru", LogitBiasFile: strings.Repeat("x", 4097)})}}); !reflect.DeepEqual(errs,
		[]FieldError{{"models[0].variants[0].logit_bias_file", "value is longer than 4096 bytes"}}) {
		t.Fatalf("CheckLimits long file: %v", errs)
	}
	// Ошибки файла — по ключам файла.
	_, err = loadWith(t, "", v2Llama("  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    variants:\n      ru: {logit_bias_file: '%LOCALLM_TEST_DIR%\\none.json'}\n      '-x': {logit_bias_file: '%LOCALLM_TEST_DIR%\\ru.json'}\n"))
	if err == nil || !strings.Contains(err.Error(), "models.m.variants.ru.logit_bias_file: cannot read the file") ||
		!strings.Contains(err.Error(), "models.m.variants.-x: invalid variant name") {
		t.Fatalf("file errors: %v", err)
	}
	// Ключ variants в версии 1 и в legacy — неизвестный.
	if _, errs := ParseModels([]byte("version: 1\nmodels:\n  a:\n    path: x\n    variants: {}\n")); !strings.Contains(fmt.Sprint(errs), `models.a (line 5): unknown key "variants"`) {
		t.Fatalf("version 1: %v", errs)
	}
}

// K11 §15.2, §8.2: файл списка — верный, не список, пара не из двух элементов, повтор номера, число вне диапазона,
// больше 8 МиБ, больше 400 000 пар; один файл в двух вариантах хранится один раз.
func TestK11BiasFile(t *testing.T) {
	dir := testEnv(t)
	const secret = "SENTINEL-bias-7Q"
	good := writeFile(t, filepath.Join(dir, "good.json"), "[ [0, false] , [2147483647, -100], [5, 100], [6, 0.5], [7, -1e1] ]\n")
	b, n, err := readBiasList(good)
	if err != nil || string(b) != "[[0,false],[2147483647,-100],[5,100],[6,0.5],[7,-1e1]]" || n != 5 {
		t.Fatalf("good: %q %d %v", b, n, err)
	}
	if b, n, err := readBiasList(writeFile(t, filepath.Join(dir, "empty.json"), "[]")); err != nil || string(b) != "[]" || n != 0 {
		t.Fatalf("empty: %q %d %v", b, n, err)
	}
	big := bytes.Repeat([]byte(" "), 8<<20-len("[[1,false]]"))
	exact := writeFile(t, filepath.Join(dir, "exact.json"), "[[1,false]]"+string(big))
	if _, n, err := readBiasList(exact); err != nil || n != 1 {
		t.Fatalf("8 MiB exactly: %d %v", n, err)
	}
	var pairs strings.Builder
	pairs.WriteString("[")
	for i := range 400000 {
		if i > 0 {
			pairs.WriteString(",")
		}
		fmt.Fprintf(&pairs, "[%d,false]", i)
	}
	max := writeFile(t, filepath.Join(dir, "max.json"), pairs.String()+"]")
	if _, n, err := readBiasList(max); err != nil || n != 400000 {
		t.Fatalf("400000 pairs: %d %v", n, err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"not a list", `{"1": false}`, "must be a JSON list of [token_id, bias] pairs"},
		{"not JSON", secret + "[", "must be a JSON list of [token_id, bias] pairs"},
		{"trailing data", `[[1,false]] [` + secret, "must be a JSON list of [token_id, bias] pairs"},
		{"string pair", `["` + secret + `"]`, "entry 0 must be a pair [token_id, bias]"},
		{"three elements", `[[1,false],[2,1,3]]`, "entry 1 must be a pair [token_id, bias]"},
		{"one element", `[[1]]`, "entry 0 must be a pair [token_id, bias]"},
		{"repeated token", `[[1,false],[2,1],[1,-1]]`, "entry 2: token_id is repeated"},
		{"negative token", `[[-1,false]]`, "entry 0: token_id must be an integer from 0 to 2147483647"},
		{"token too big", `[[2147483648,false]]`, "entry 0: token_id must be an integer from 0 to 2147483647"},
		{"fractional token", `[[1.5,false]]`, "entry 0: token_id must be an integer from 0 to 2147483647"},
		{"string token", `[["1",false]]`, "entry 0: token_id must be an integer from 0 to 2147483647"},
		{"bias too big", `[[1,100.5]]`, "entry 0: bias must be false or a number from -100 to 100"},
		{"bias too small", `[[1,-101]]`, "entry 0: bias must be false or a number from -100 to 100"},
		{"bias true", `[[1,true]]`, "entry 0: bias must be false or a number from -100 to 100"},
		{"bias string", `[[1,"` + secret + `"]]`, "entry 0: bias must be false or a number from -100 to 100"},
		{"bias null", `[[1,null]]`, "entry 0: bias must be false or a number from -100 to 100"},
		{"larger than 8 MiB", "[[1,false]]" + string(big) + " ", "file is larger than 8 MiB"},
		{"more than 400000 pairs", pairs.String() + ",[400000,false]]", "at most 400000 pairs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeFile(t, filepath.Join(dir, "bad.json"), tc.text)
			if _, _, err := readBiasList(p); err == nil || err.Error() != tc.want {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			// Через каталог: поле варианта, текст без содержимого файла и без пути.
			_, errs := (&Config{}).WithModels(&ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "l", Kind: "llama", Dir: dir}},
				Models: []DocModel{{ID: "m", Runtime: "l", Path: filepath.Join(dir, "model.gguf"), Variants: []DocVariant{{Name: "ru", LogitBiasFile: p}}}}})
			if !reflect.DeepEqual(errs, []FieldError{{"models[0].variants[0].logit_bias_file", tc.want}}) {
				t.Fatalf("catalog errs %+v", errs)
			}
		})
	}
	if _, _, err := readBiasList(dir); err == nil || err.Error() != "cannot read the file" {
		t.Fatalf("directory: %v", err)
	}
	if _, _, err := readBiasList(filepath.Join(dir, secret+".json")); err == nil || err.Error() != "cannot read the file" {
		t.Fatalf("missing: %v", err)
	}
	// Один файл в двух вариантах (и под разными написаниями пути) — один срез; прочитан один раз.
	opened := countOpens(t)
	c, err := loadWith(t, "", v2Llama("  m:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    profiles:\n      p: []\n"+
		"    variants:\n      a: {logit_bias_file: '%LOCALLM_TEST_DIR%\\good.json'}\n      b: {logit_bias_file: '%LOCALLM_TEST_DIR%\\GOOD.json'}\n"+
		"  g:\n    runtime: l\n    path: '%LOCALLM_TEST_DIR%\\model.gguf'\n    variants:\n      c: {logit_bias_file: '%LOCALLM_TEST_DIR%\\.\\good.json'}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var all [][]byte
	for _, m := range c.Models {
		for _, v := range m.Variants {
			all = append(all, v.Bias)
		}
	}
	if len(all) != 5 {
		t.Fatalf("variants %d", len(all))
	}
	for _, b := range all[1:] {
		if &b[0] != &all[0][0] || len(b) != len(all[0]) {
			t.Fatal("bias list stored more than once")
		}
	}
	if len(*opened) != 1 || len(c.BiasLists) != 1 || c.BiasLists[0].Entries != 5 {
		t.Fatalf("opened %q lists %+v", *opened, c.BiasLists)
	}
}

// YAML-строки, которые ломают простую запись: кавычки, двоеточие, решётка, скобки, переводы строк, управляющие символы.
var yamlBreakers = []string{`C:\a: b`, `C:\it's\x.json`, `C:\#x\y.json`, `{x}`, `[a, b]`, `- x`, "a\nb", "a\r\nb", "\u2028", "\u0085", "tab\there",
	`"q"`, `C:\x\ `, ` C:\lead`, `@x`, "`x`", `&a *b`, `!tag`, `%TEMP%\x.json`, `%%`, "кириллица\\ru.json", "\x7f", "", "null", "~", "true"}

// K12 §15.2, §5.7: случайные документы с рантаймами и вариантами → EncodeModels → ParseModels → тот же документ.
func TestK12VariantsRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(12))
	pick := func(a []string) string { return a[rng.Intn(len(a))] }
	names := []string{"ru", "ru-soft", "1.5", "true", "null", "a_b", "X.Y", "007", "no", "on"}
	for iter := range 300 {
		doc := &ModelsDoc{Version: 2}
		for r := range rng.Intn(3) {
			dr := DocRuntime{ID: fmt.Sprintf("r%d", r), Kind: KindLlama, Dir: pick(yamlBreakers)}
			if rng.Intn(2) == 0 {
				dr.Kind = KindStrata
			} else if rng.Intn(2) == 0 {
				dr.ModelsDirs = []string{pick(yamlBreakers), pick(yamlBreakers)}
			}
			doc.Runtimes = append(doc.Runtimes, dr)
		}
		for m := range rng.Intn(4) {
			dm := DocModel{ID: fmt.Sprintf("m%d", m), Runtime: "r0", Path: pick(yamlBreakers)}
			if rng.Intn(2) == 0 {
				dm.Args = []string{pick(yamlBreakers)}
			}
			if rng.Intn(2) == 0 {
				dm.Profiles = []DocProfile{{Name: "p", Args: []string{pick(yamlBreakers)}}}
			}
			perm := rng.Perm(len(names))
			for _, k := range perm[:rng.Intn(4)] {
				dm.Variants = append(dm.Variants, DocVariant{Name: names[k], LogitBiasFile: pick(yamlBreakers)})
			}
			doc.Models = append(doc.Models, dm)
		}
		data := EncodeModels(doc)
		got, errs := ParseModels(data)
		if errs != nil || !reflect.DeepEqual(got, doc) {
			t.Fatalf("iteration %d: errs %v\n%s\ngot  %+v\nwant %+v", iter, errs, data, got, doc)
		}
	}
	// Формат §5.7: вариант — одной строкой, после profiles.
	doc := &ModelsDoc{Version: 2, Runtimes: []DocRuntime{{ID: "s", Kind: KindStrata, Dir: `C:\S`}}, Models: []DocModel{{ID: "q", Runtime: "s",
		Path: `C:\S\q.json`, Profiles: []DocProfile{{Name: "128k", Args: []string{"--max-context", "131072"}}},
		Variants: []DocVariant{{Name: "ru-soft", LogitBiasFile: `C:\S\russian\soft.json`}, {Name: "true", LogitBiasFile: "it's"}}}}}
	want := modelsHeader + "version: 2\nruntimes:\n  s:\n    kind: strata\n    dir: 'C:\\S'\nmodels:\n  q:\n    runtime: s\n    path: 'C:\\S\\q.json'\n" +
		"    profiles:\n      128k: ['--max-context', '131072']\n    variants:\n      ru-soft: {logit_bias_file: 'C:\\S\\russian\\soft.json'}\n" +
		"      'true': {logit_bias_file: 'it''s'}\n"
	if got := string(EncodeModels(doc)); got != want {
		t.Fatalf("encoded:\n%s\nwant:\n%s", got, want)
	}
	// Ошибки схемы variants.
	head := "version: 2\nmodels:\n  a:\n    runtime: l\n    path: x\n    variants:"
	for _, tc := range []struct{ text, want string }{
		{" [a]\n", "models.a.variants (line 6): must be a mapping of variant name to settings"},
		{"\n      ru: x\n", "models.a.variants.ru (line 7): must be a mapping with logit_bias_file"},
		{"\n      ru: {logit_bias_file: x}\n      ru: {logit_bias_file: y}\n", "models.a.variants.ru (line 8): duplicate variant name"},
		{"\n      ru: {logit_bias_file: x, entries: 1}\n", `models.a.variants.ru (line 7): unknown key "entries"`},
		{"\n      ru: {logit_bias_file: x, logit_bias_file: y}\n", `models.a.variants.ru (line 7): duplicate key "logit_bias_file"`},
		{"\n      ru: {logit_bias_file: [x]}\n", "models.a.variants.ru.logit_bias_file (line 7): must be a string"},
	} {
		if _, errs := ParseModels([]byte(head + tc.text)); !strings.Contains(fmt.Sprint(errs), tc.want) {
			t.Errorf("%q: want %q, got %v", tc.text, tc.want, errs)
		}
	}
	for _, text := range []string{head + " {}\n", head + "\n"} {
		if d, errs := ParseModels([]byte(text)); errs != nil || d.Models[0].Variants != nil {
			t.Errorf("%q: %+v %v", text, d, errs)
		}
	}
	// clone копирует варианты.
	c := doc.clone()
	c.Models[0].Variants[0].Name = "x"
	if doc.Models[0].Variants[0].Name != "ru-soft" {
		t.Fatal("clone shares variants")
	}
}

// K15 (г) §15.2 для файла варианта: убранная папка моделей с файлом варианта — ошибка с полем модели; исключение PV8
// для logit_bias_file при перепривязке не действует.
func TestK15VariantFileRoots(t *testing.T) {
	e := newPanelEnv(t)
	ru1 := touch(t, filepath.Join(e.r1, "ru.json"))
	ru2 := touch(t, filepath.Join(e.r2, "ru.json"))
	hand := touch(t, filepath.Join(e.out, "ru.json"))
	ref := e.refDoc(
		DocModel{ID: "n", Runtime: "l1", Path: e.a2, Variants: []DocVariant{{Name: "ru", LogitBiasFile: ru1}, {Name: "b", LogitBiasFile: ru2}}},
		DocModel{ID: "x", Runtime: "l1", Path: e.a2, Variants: []DocVariant{{Name: "ru", LogitBiasFile: hand}}},
	)
	check := func(t *testing.T, d *ModelsDoc, want []FieldError) {
		t.Helper()
		if errs := CheckPanel(e.c, ref, d); !reflect.DeepEqual(errs, want) {
			t.Fatalf("errs %+v\nwant %+v", errs, want)
		}
	}
	t.Run("unchanged", func(t *testing.T) { check(t, body(ref), nil) })
	t.Run("root with a variant file removed", func(t *testing.T) {
		d := body(ref)
		d.Runtimes[0].ModelsDirs = []string{e.r2}
		check(t, d, []FieldError{{"models[0].variants[0].logit_bias_file", msgPanelOutside}})
	})
	t.Run("rebound model loses the exemption", func(t *testing.T) {
		d := body(ref)
		d.Models[1].Runtime = "l2"
		check(t, d, []FieldError{{"models[1].variants[0].logit_bias_file", msgPanelOutside}})
	})
	t.Run("rebound to a runtime without the root", func(t *testing.T) {
		d := body(ref)
		d.Models[0].Runtime = "l2"
		check(t, d, []FieldError{{"models[0].variants[0].logit_bias_file", msgPanelOutside}})
	})
	t.Run("rebound to strata", func(t *testing.T) {
		d := body(ref)
		d.Models[1].Runtime = "s"
		d.Models[1].Path = e.rc
		check(t, d, []FieldError{{"models[1].variants[0].logit_bias_file", msgPanelOutside}})
	})
	t.Run("hand file at a new model of the same runtime", func(t *testing.T) {
		d := body(ref)
		d.Models = append(d.Models, DocModel{ID: "z", Runtime: "l1", Path: e.a2, Variants: []DocVariant{{Name: "ru", LogitBiasFile: hand}}})
		check(t, d, nil)
	})
	t.Run("hand file at a new model of another runtime", func(t *testing.T) {
		d := body(ref)
		d.Models = append(d.Models, DocModel{ID: "z", Runtime: "l2", Path: e.a2, Variants: []DocVariant{{Name: "ru", LogitBiasFile: hand}}})
		check(t, d, []FieldError{{"models[2].variants[0].logit_bias_file", msgPanelOutside}})
	})
	t.Run("hand file moved to another field", func(t *testing.T) {
		d := body(ref)
		d.Models[0].Path = hand
		check(t, d, []FieldError{{"models[0].path", msgPanelOutside}})
	})
}

// PV13 (§5.6): файл списка вне папок рантайма модели — ошибка до чтения: подменённая функция открытия не вызывается;
// обходы через .., junction, %VAR%, UNC, \\?\ и управляющие символы отвергаются.
func TestPV13BiasFileNotOpened(t *testing.T) {
	e := newPanelEnv(t)
	opened := countOpens(t)
	outside := writeFile(t, filepath.Join(e.out, "ru.json"), "[[1,false]]")
	inside := writeFile(t, filepath.Join(e.r1, "ru.json"), "[[1,false]]")
	junction(t, filepath.Join(e.r1, "j"), e.out)
	t.Setenv("LOCALLM_TEST_OUT", e.out)
	vol := filepath.VolumeName(e.base)
	for _, tc := range []struct{ name, file, want string }{
		{"outside", outside, msgPanelOutside},
		{"dot dot", filepath.Join(e.r1) + `\..\out\ru.json`, msgPanelOutside},
		{"junction", filepath.Join(e.r1, "j", "ru.json"), msgPanelOutside},
		{"env", `%LOCALLM_TEST_OUT%\ru.json`, msgPanelEnv},
		{"UNC", `\\localhost\` + strings.TrimSuffix(vol, ":") + `$` + strings.TrimPrefix(outside, vol), msgPanelOutside},
		{"prefix", `\\?\` + outside, msgPanelPlain},
		{"stream", inside + ":x", msgPanelPlain},
		{"relative", "ru.json", msgPanelPlain},
		{"control", inside + "\x01", msgPanelControl},
		{"empty", "", msgPanelControl},
		{"other runtime root", writeFile(t, filepath.Join(e.base, "r3", "ru.json"), "[]"), msgPanelOutside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := body(e.refDoc(DocModel{ID: "m", Runtime: "l1", Path: e.a1, Variants: []DocVariant{{Name: "ok", LogitBiasFile: inside}, {Name: "ru", LogitBiasFile: tc.file}}}))
			if errs := CheckPanel(e.c, nil, d); !reflect.DeepEqual(errs, []FieldError{{"models[0].variants[1].logit_bias_file", tc.want}}) {
				t.Fatalf("errs %+v", errs)
			}
			if len(*opened) != 0 {
				t.Fatalf("opened %q", *opened)
			}
		})
	}
	// Внутри корней — PV13 пройдено; читает файл только сборка каталога.
	d := body(e.refDoc(DocModel{ID: "m", Runtime: "l1", Path: e.a1, Variants: []DocVariant{{Name: "ru", LogitBiasFile: inside}}}))
	if errs := CheckPanel(e.c, nil, d); errs != nil {
		t.Fatalf("inside: %+v", errs)
	}
	if len(*opened) != 0 {
		t.Fatalf("opened by CheckPanel: %q", *opened)
	}
	if _, errs := e.c.WithModels(d); errs != nil || !slices.Equal(*opened, []string{inside}) {
		t.Fatalf("WithModels: %v, opened %q", errs, *opened)
	}
}

// Q3: структурные пределы (модели, профили, варианты, 512 имён) файла проверяются до разворачивания каталога и чтения
// файлов списков: сгенерированный файл сверх пределов отвергается без открытия списков.
func TestVariantLimitsBeforeRead(t *testing.T) {
	dir := testEnv(t)
	writeFile(t, filepath.Join(dir, "ru.json"), "[[1,false]]")
	opened := countOpens(t)
	var b strings.Builder
	for _, id := range []string{"a", "b"} {
		fmt.Fprintf(&b, "  %s:\n    runtime: l\n    path: '%%LOCALLM_TEST_DIR%%\\model.gguf'\n    profiles:\n", id)
		for p := range 32 {
			fmt.Fprintf(&b, "      p%d: []\n", p)
		}
		b.WriteString("    variants:\n")
		for v := range 8 {
			fmt.Fprintf(&b, "      v%d: {logit_bias_file: '%%LOCALLM_TEST_DIR%%\\ru.json'}\n", v)
		}
	}
	_, err := loadWith(t, "", v2Llama(b.String()))
	if err == nil || !strings.Contains(err.Error(), "models: at most 512 client names") {
		t.Fatalf("load: %v", err)
	}
	if strings.Count(err.Error(), "\n") != 1 { // одна строка ошибки после заголовка
		t.Fatalf("more than the limit error: %v", err)
	}
	if len(*opened) != 0 {
		t.Fatalf("opened %d files", len(*opened))
	}
	more := strings.Replace(v2Llama(b.String()), "      v7:", "      v8: {logit_bias_file: x}\n      v7:", 1)
	if _, err := loadWith(t, "", more); err == nil || !strings.Contains(err.Error(), "models.a.variants: at most 8 variants") || len(*opened) != 0 {
		t.Fatalf("9 variants: %v, opened %d", err, len(*opened))
	}
}

// Q4, §5.5 п. 23: у вариантов модели недоступного рантайма проверяются только имена и пределы — пустой путь и
// нераскрываемая переменная не ошибка; при доступном рантайме те же значения — ошибки.
func TestUnavailableVariantPathNotChecked(t *testing.T) {
	dir := testEnv(t)
	vs := []DocVariant{{Name: "a", LogitBiasFile: ""}, {Name: "b", LogitBiasFile: `%LOCALLM_NO_SUCH_VAR%\x.json`}}
	doc := func(rtDir string) *ModelsDoc {
		return &ModelsDoc{RuntimesSet: true, Runtimes: []DocRuntime{{ID: "l", Kind: "llama", Dir: rtDir}},
			Models: []DocModel{{ID: "m", Runtime: "l", Path: filepath.Join(dir, "model.gguf"), Variants: vs}}}
	}
	c, errs := (&Config{}).WithModels(doc(filepath.Join(dir, "gone")))
	if errs != nil {
		t.Fatalf("unavailable: %v", errs)
	}
	if !reflect.DeepEqual(c.ClientIDs(), []string{"m", "m-a", "m-b"}) || c.Models[0].Variants[0].Bias != nil {
		t.Fatalf("catalog %q", c.ClientIDs())
	}
	if _, errs := (&Config{}).WithModels(doc(dir)); len(errs) != 2 || errs[0].Field != "models[0].variants[0].logit_bias_file" ||
		errs[1].Field != "models[0].variants[1].logit_bias_file" {
		t.Fatalf("available: %v", errs)
	}
}

// Q5, Q6: границы bias сравниваются без округления; компактный срез не держит ёмкость исходного файла.
func TestBiasListBounds(t *testing.T) {
	for text, ok := range map[string]bool{
		"[[1,100]]": true, "[[1,-100]]": true, "[[1,100.0]]": true, "[[1,1e2]]": true, "[[1,-1E+2]]": true, "[[1,0.5e-300]]": true,
		"[[1,100.0000000000000001]]": false, "[[1,-100.0000000000000001]]": false, "[[1,1.00000000000000001e2]]": false,
		"[[1,1e400]]": false, "[[1,-0]]": true,
	} {
		_, _, err := parseBiasList([]byte(text))
		if (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
	b, n, err := parseBiasList([]byte("[ [1, false] ,\n  [2, 3] ]" + strings.Repeat(" ", 4096)))
	if err != nil || n != 2 || string(b) != "[[1,false],[2,3]]" || cap(b) != len(b) {
		t.Fatalf("%q %d %v cap %d", b, n, err, cap(b))
	}
}
