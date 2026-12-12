package kinds

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// «Флаги, которые сервер переписывает» (§6.4). Правила Qwen4 повторяют extra_args (terminal\current\serve\
// qwen4_kind.py:179, Terminal 0.1.75.2; в 0.1.75.0 — строка 133, тело то же) и is_qwen4 (qwen4_kind.py:36):
// после общей сборки аргументов сервер заново ставит флаги черновика. Строки таблицы проверяются сверху вниз,
// действует первая подходящая; всё, что зависит от того, чего хост до запуска не видит, — отказ.
// Дополнительная строка по итогу проверки: у run-конфигов общего engine_args (не Qwen4),
// где drafting не off и не mtp (по умолчанию — авто), drafting.apply (strata_control/drafting.py) выбирает DFlash2 и
// заменяет --spec и --spec-min-p.

const (
	qwen4Arch      = "qwen4exp_q4_lite"
	qwen4Reference = "component:strata-q4-lite"
	minPText       = "--spec-min-p is fixed at 0.5 by Strata's draft layer for this model; remove it or turn the draft layer off in Strata"
)

// qwen4GGUFBuilds — GGUF_BUILDS strata_control/qwen4_family.py (Terminal 0.1.75.2): имя модели сборки GGUF —
// "qwen4-35b-a3b-" + имя сборки в нижнем регистре (build_of_model_name).
var qwen4GGUFBuilds = []string{"UD-Q4_K_XL", "UD-IQ4_XS", "UD-IQ3_XXS", "UD-Q5_K_XL", "UD-Q6_K_XL", "UD-Q8_K_XL"}

var specRe = regexp.MustCompile(`^[1-9][0-9]?$`)

var draftFlags = []string{"--spec", "--spec-min-p"}

func draftRefusal(flag, format string) *Refusal {
	return &Refusal{Key: flag, Message: fmt.Sprintf(format, flag), Warning: WarnOverrideNotApplied}
}

func rawString(rc *RunConfig, key string) (string, bool) {
	v, ok := pyValue(rc.raw[key])
	if !ok || v == nil {
		return "", false
	}
	return pyStr(v), true
}

// exeBase — имя программы из exe в нижнем регистре, как в is_qwen4 и is_strata_q4_exe.
func exeBase(rc *RunConfig) string {
	return strings.ToLower(rc.Exe[strings.LastIndex(strings.ReplaceAll(rc.Exe, `\`, "/"), "/")+1:])
}

// isQwen4 — is_qwen4: arch, ссылка на программу или имя программы strata-q4-lite.
func isQwen4(rc *RunConfig) bool {
	exe := exeBase(rc)
	arch, _ := rawString(rc, "arch")
	return arch == qwen4Arch || rc.Exe == qwen4Reference || strings.HasPrefix(rc.Exe, qwen4Reference+"/") ||
		strings.HasPrefix(exe, "strata-q4-lite")
}

// existingFile — абсолютный путь называет обычный файл.
func existingFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// draftRule — таблица §6.4 для переопределений --spec и --spec-min-p. Возвращает K для ключа qwen4_mtp_spec (0 — не
// менять) или первый отказ. Файлы (qwen4_loop, dense.bin) проверяются при каждом вызове.
func draftRule(rc *RunConfig, final []string, over [][]string) (int, *Refusal) {
	var flags []string
	for _, g := range over {
		if isOneOf(g[0], draftFlags) && !isOneOf(g[0], flags) {
			flags = append(flags, g[0])
		}
	}
	if len(flags) == 0 {
		return 0, nil
	}
	value := func(flag string) string { // значение группы флага в итоговом списке (переопределение — последнее)
		v := ""
		for _, g := range groups(final) {
			if g[0] == flag && len(g) == 2 {
				v = g[1]
			} else if g[0] == flag {
				v = "\x00"
			}
		}
		return v
	}
	if !isQwen4(rc) {
		d, _ := rawString(rc, "drafting")
		switch strings.ToLower(strings.TrimSpace(d)) { // normalize() strata_control/drafting.py
		case "mtp": // слой MTP должен быть на диске, иначе decide выбирает DFlash2 или ничего и убирает флаги MTP
			// "mtp": false: engine_args (serve/server.py:4090 в 0.1.75.2, :4084 в 0.1.75.0) по draft_layer.is_off
			// исходного конфига убирает --mtp, --spec-min-p и --batch-mtp (draft_layer.strip); --spec остаётся
			if v, ok := pyValue(rc.raw["mtp"]); ok && v == false && isOneOf("--spec-min-p", flags) {
				return 0, draftRefusal("--spec-min-p", `%s cannot be applied: with "mtp": false Strata starts without the draft layer and removes this flag; remove it from the model's args`)
			}
			if r := mtpLayerMissing(final, flags[0]); r != nil {
				return 0, r
			}
			return 0, nil
		case "off": // drafting.apply убирает флаги MTP (strip_mtp_flags), в том числе --spec-min-p; --spec остаётся
			if isOneOf("--spec-min-p", flags) {
				return 0, draftRefusal("--spec-min-p", `%s cannot be applied: with "drafting": "off" Strata removes the draft layer's flags, this one included; remove it from the model's args`)
			}
			return 0, nil
		}
		return 0, draftRefusal(flags[0], `%s cannot be applied: Strata picks the drafter for this model ("drafting" is not off or mtp) and sets its own draft flags; remove it from the model's args or choose the drafting in Strata`)
	}
	// Относительные qwen4_loop и qwen4_mtp сервер разрешил бы от своего рабочего каталога; хост их до запуска не
	// проверяет — отказ с понятной причиной.
	const relative = "%s cannot be applied: %s is a relative path, which locallm-host cannot check before the start; write it as an absolute path in the run config"
	if v, ok := pyValue(rc.raw["qwen4_loop"]); ok && pyTruthy(v) && !filepath.IsAbs(pyStr(v)) {
		return 0, &Refusal{Key: flags[0], Message: fmt.Sprintf(relative, flags[0], "qwen4_loop"), Warning: WarnOverrideNotApplied}
	}
	// 1. qwen4_loop называет существующий файл — при любом состоянии слоя черновика
	if v, ok := pyValue(rc.raw["qwen4_loop"]); ok && pyTruthy(v) && existingFile(pyStr(v)) {
		return 0, draftRefusal(flags[0], "%s cannot be applied: Strata replaces the draft flags while qwen4_loop names a file; remove it from the model's args or turn Loop off in Strata")
	}
	// 2. отдельная программа strata-q4-lite (сборки .strata): свой разбор флагов
	exe := exeBase(rc)
	if strings.HasPrefix(rc.Exe, qwen4Reference+"/") || strings.HasPrefix(exe, "strata-q4-lite") {
		return 0, draftRefusal(flags[0], "%s cannot be applied: this build runs on strata-q4-lite, whose flags locallm-host does not pass through; remove it from the model's args")
	}
	mtpV, _ := pyValue(rc.raw["qwen4_mtp"])
	modeV, _ := pyValue(rc.raw["qwen4_mtp_mode"])
	mode := ""
	if pyTruthy(modeV) {
		mode = strings.ToLower(pyStr(modeV))
	}
	mtpOff := false
	if v, ok := pyValue(rc.raw["mtp"]); ok && v == false {
		mtpOff = true
	}
	if pyTruthy(mtpV) && mode != "off" && !mtpOff {
		if !filepath.IsAbs(pyStr(mtpV)) { // путь слоя проверяется только при включённом слое
			return 0, &Refusal{Key: flags[0], Message: fmt.Sprintf(relative, flags[0], "qwen4_mtp"), Warning: WarnOverrideNotApplied}
		}
		name, _ := rawString(rc, "model_name")
		backend, _ := rawString(rc, "backend")
		gguf := false
		for _, b := range qwen4GGUFBuilds {
			if strings.ToLower(name) == "qwen4-35b-a3b-"+strings.ToLower(b) {
				gguf = true
			}
		}
		// 4. слой включён, но файла слоя нет
		if !existingFile(filepath.Join(pyStr(mtpV), "dense.bin")) {
			return 0, draftRefusal(flags[0], "%s cannot be applied: the file of Strata's draft layer (dense.bin in qwen4_mtp) is missing, so Strata turns the layer off and sets its own --spec; remove it from the model's args or prepare the layer again in Strata")
		}
		// 3. слой включён, сборка GGUF на программе strata и файл слоя есть (у Mac своя форма флагов — отказ)
		if rc.Exe != qwen4Reference || !gguf || strings.EqualFold(backend, "metal") {
			return 0, draftRefusal(flags[0], "%s cannot be applied: Strata sets the draft flags itself for this build; remove it from the model's args")
		}
		k := 0
		for _, f := range flags {
			v := value(f)
			switch f {
			case "--spec":
				if !specRe.MatchString(v) {
					return 0, &Refusal{Key: f, Message: "--spec must be a whole number from 1 to 99 for Strata's draft layer (qwen4_mtp_spec)", Warning: WarnOverrideNotApplied}
				}
				k, _ = strconv.Atoi(v)
			case "--spec-min-p":
				if v != "0.5" {
					return 0, &Refusal{Key: f, Message: minPText, Warning: WarnOverrideNotApplied}
				}
			}
		}
		return k, nil
	}
	// 5–6. слой выключен: --spec передаётся как есть, если в итоговом списке нет флагов, которые включают замену
	for _, f := range []string{"--mtp", "--spec-min-p", "--batch-mtp"} {
		if isOneOf(f, final) {
			return 0, draftRefusal(flags[0], "%s cannot be applied: with the draft layer off Strata replaces the draft flags with --spec 2 (--mtp, --spec-min-p or --batch-mtp is in the args); remove it from the model's args")
		}
	}
	return 0, nil
}

// mtpLayerMissing — повтор mtp_ready (strata_control/drafting.py, Terminal 0.1.75.0 и 0.1.75.2) по итоговому списку:
// слой есть, если --mtp нет, значения нет или оно число, либо в папке --mtp есть experts.bin или рядом с ней
// mtp-q2_0.gguf. Относительную папку сервер искал бы от своего рабочего каталога — отказ с понятной причиной.
func mtpLayerMissing(final []string, flag string) *Refusal {
	i := slices.Index(final, "--mtp")
	if i < 0 || i+1 >= len(final) {
		return nil
	}
	v := final[i+1]
	if v != "" && strings.TrimFunc(v, unicode.IsDigit) == "" {
		return nil
	}
	if !filepath.IsAbs(v) {
		return &Refusal{Key: flag, Message: fmt.Sprintf("%s cannot be applied: the --mtp folder is a relative path, which locallm-host cannot check before the start; write it as an absolute path", flag), Warning: WarnOverrideNotApplied}
	}
	if existingFile(filepath.Join(v, "experts.bin")) || existingFile(filepath.Join(filepath.Dir(v), "mtp-q2_0.gguf")) {
		return nil
	}
	return &Refusal{Key: flag, Message: fmt.Sprintf(`%s cannot be applied: with "drafting": "mtp" Strata needs the MTP layer (experts.bin in the --mtp folder), which is missing, so it starts another drafter or none and drops the draft flags; remove it from the model's args or download the MTP layer in Strata`, flag), Warning: WarnOverrideNotApplied}
}
