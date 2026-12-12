package kinds_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

const minPText = "--spec-min-p is fixed at 0.5 by Strata's draft layer for this model; remove it or turn the draft layer off in Strata"

// qwen4Files — временный каталог с папкой слоя черновика (dense.bin), пустой папкой слоя и файлом Loop.
type qwen4Files struct{ mtp, mtpEmpty, mtpGone, loop, loopGone string }

func newQwen4Files(t *testing.T) qwen4Files {
	t.Helper()
	dir := t.TempDir()
	f := qwen4Files{
		mtp:      filepath.Join(dir, "mtp-rt"),
		mtpEmpty: filepath.Join(dir, "mtp-empty"),
		mtpGone:  filepath.Join(dir, "mtp-gone"),
		loop:     filepath.Join(dir, "loop.gguf"),
		loopGone: filepath.Join(dir, "loop-gone.gguf"),
	}
	stub(t, filepath.Join(f.mtp, "dense.bin"), "x")
	if err := os.MkdirAll(f.mtpEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	stub(t, f.loop, "x")
	return f
}

var qwen4Args = []string{"--pack", `C:\Strata-Q4\packs\qwen4`, "--kv", "int8", "--spec", "2", "--max-context", "262144", "--kv-resident", "32768"}

// qwen4RC — run-конфиг Qwen4 владельца (сборка GGUF, слой черновика включён) с изменёнными ключами; nil удаляет ключ.
func qwen4RC(f qwen4Files, args []string, change obj) obj {
	cfg := obj{
		"exe": "component:strata-q4-lite", "arch": "qwen4exp_q4_lite", "model_name": "qwen4-35b-a3b-ud-q4_k_xl",
		"tokenizer": `C:\Strata-Q4\packs\qwen4\tokenizer`, "args": args,
		"qwen4_mtp": f.mtp, "qwen4_mtp_mode": "on", "qwen4_mtp_spec": 3, "drafting": "off", "gpu": 0,
	}
	for k, v := range change {
		if v == nil {
			delete(cfg, k)
		} else {
			cfg[k] = v
		}
	}
	return cfg
}

type draftCase struct {
	name     string
	change   obj
	args     []string // nil — qwen4Args
	profile  []string
	wantKey  string // "" — принимается
	wantMsg  string
	wantSpec any // значение qwen4_mtp_spec в производном конфиге
	install  bool
}

func draftCases(f qwen4Files) []draftCase {
	off := obj{"mtp": false}
	return []draftCase{
		{name: "layer on --spec 4", profile: []string{"--spec", "4"}, wantSpec: 4.0, install: true},
		{name: "layer on --spec-min-p 0.5", profile: []string{"--spec-min-p", "0.5"}, wantSpec: 3.0, install: true},
		{name: "layer on --spec-min-p 0.7", profile: []string{"--spec-min-p", "0.7"}, wantKey: "--spec-min-p", wantMsg: minPText},
		{name: "layer on --spec 0", profile: []string{"--spec", "0"}, wantKey: "--spec"},
		{name: "layer on --spec 100", profile: []string{"--spec", "100"}, wantKey: "--spec"},
		{name: "layer on --spec 04", profile: []string{"--spec", "04"}, wantKey: "--spec"},
		{name: "layer on --spec 99", profile: []string{"--spec", "99"}, wantSpec: 99.0, install: true},
		{name: "no dense.bin", change: obj{"qwen4_mtp": f.mtpEmpty}, profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "no layer folder", change: obj{"qwen4_mtp": f.mtpGone}, profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "no dense.bin min-p", change: obj{"qwen4_mtp": f.mtpEmpty}, profile: []string{"--spec-min-p", "0.5"}, wantKey: "--spec-min-p"},
		{name: "loop file layer on", change: obj{"qwen4_loop": f.loop}, profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "loop file layer off", change: obj{"qwen4_loop": f.loop, "mtp": false}, profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "loop file min-p", change: obj{"qwen4_loop": f.loop}, profile: []string{"--spec-min-p", "0.5"}, wantKey: "--spec-min-p"},
		{name: "loop missing layer off", change: obj{"qwen4_loop": f.loopGone, "mtp": false}, profile: []string{"--spec", "4"}, wantSpec: 3.0, install: true},
		{name: "standalone program", change: obj{"exe": "component:strata-q4-lite/strata-q4-lite"}, profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "standalone program min-p", change: obj{"exe": "component:strata-q4-lite/strata-q4-lite"}, profile: []string{"--spec-min-p", "0.5"}, wantKey: "--spec-min-p"},
		{name: "layer off", change: off, profile: []string{"--spec", "4"}, wantSpec: 3.0, install: true},
		{name: "layer off by mode", change: obj{"qwen4_mtp_mode": "OFF"}, profile: []string{"--spec", "4"}, wantSpec: 3.0, install: true},
		{name: "layer off no key", change: obj{"qwen4_mtp": nil}, profile: []string{"--spec", "4"}, wantSpec: 3.0, install: true},
		{name: "layer off with --mtp", change: off, args: with(qwen4Args, "--mtp", `C:\x`), profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "layer off with --batch-mtp", change: off, args: with(qwen4Args, "--batch-mtp", "1"), profile: []string{"--spec", "4"}, wantKey: "--spec"},
		{name: "layer off min-p", change: off, profile: []string{"--spec-min-p", "0.5"}, wantKey: "--spec-min-p"},
		{name: "relative loop path", change: obj{"qwen4_loop": `models\loop.gguf`, "mtp": false}, profile: []string{"--spec", "4"}, wantKey: "--spec",
			wantMsg: "--spec cannot be applied: qwen4_loop is a relative path, which locallm-host cannot check before the start; write it as an absolute path in the run config"},
		{name: "relative layer path", change: obj{"qwen4_mtp": `models\mtp-rt`}, profile: []string{"--spec", "4"}, wantKey: "--spec",
			wantMsg: "--spec cannot be applied: qwen4_mtp is a relative path, which locallm-host cannot check before the start; write it as an absolute path in the run config"},
		{name: "relative layer path, layer off", change: obj{"qwen4_mtp": `models\mtp-rt`, "mtp": false}, profile: []string{"--spec", "4"}, wantSpec: 3.0},
		{name: "relative layer path, mode off", change: obj{"qwen4_mtp": `models\mtp-rt`, "qwen4_mtp_mode": "off"}, profile: []string{"--spec", "4"}, wantSpec: 3.0},
		{name: "other flags pass", profile: []string{"--kv", "fp16", "--prefill", "1024", "--max-context", "131072"}, wantSpec: 3.0, install: true},
	}
}

// U4 (ж) §15.2 и таблица «Флаги, которые сервер переписывает» §6.4 (AC39).
func TestU4Qwen4Draft(t *testing.T) {
	f := newQwen4Files(t)
	for _, c := range draftCases(f) {
		t.Run(c.name, func(t *testing.T) {
			args := c.args
			if args == nil {
				args = qwen4Args
			}
			rc := readRC(t, qwen4RC(f, args, c.change))
			r, err := kinds.Derive(rc, input([]string{"--max-context", "262144"}, c.profile))
			ins, ierr := kinds.Inspect(rc, []string{"--max-context", "262144"}, c.profile)
			if ierr != nil {
				t.Fatal(ierr)
			}
			if c.wantKey != "" {
				refusal(t, err, c.wantKey, c.wantMsg)
				if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnOverrideNotApplied}) {
					t.Fatalf("warnings %q", ins.Warnings)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(ins.Warnings) != 0 {
				t.Fatalf("warnings %q", ins.Warnings)
			}
			if got := field(t, derived(t, r), "qwen4_mtp_spec"); got != c.wantSpec {
				t.Fatalf("qwen4_mtp_spec %v, want %v", got, c.wantSpec)
			}
			for i := 0; i+1 < len(c.profile); i += 2 {
				at := slices.Index(r.Args, c.profile[i])
				if at < 0 || r.Args[at+1] != c.profile[i+1] || slices.Contains(r.Args[at+1:], c.profile[i]) {
					t.Fatalf("args %q lack one group %s %s", r.Args, c.profile[i], c.profile[i+1])
				}
			}
		})
	}
	t.Run("files checked on every call", func(t *testing.T) {
		dir := t.TempDir()
		mtp := filepath.Join(dir, "mtp")
		stub(t, filepath.Join(mtp, "dense.bin"), "x")
		rc := readRC(t, qwen4RC(qwen4Files{mtp: mtp}, qwen4Args, nil))
		in := input(nil, []string{"--spec", "4"})
		if _, err := kinds.Derive(rc, in); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(mtp, "dense.bin")); err != nil {
			t.Fatal(err)
		}
		_, err := kinds.Derive(rc, in)
		refusal(t, err, "--spec", "")
		loop := filepath.Join(dir, "loop.gguf")
		rc = readRC(t, qwen4RC(qwen4Files{mtp: mtp}, qwen4Args, obj{"mtp": false, "qwen4_loop": loop}))
		if _, err := kinds.Derive(rc, in); err != nil {
			t.Fatal(err)
		}
		stub(t, loop, "x")
		_, err = kinds.Derive(rc, in)
		refusal(t, err, "--spec", "")
	})
	// S11 (08): у run-конфигов общего engine_args (QFN), где drafting не off и не mtp, сервер выбирает DFlash2 и заменяет
	// --spec и --spec-min-p; остальные флаги PV12 передаются как есть.
	t.Run("QFN drafting auto", func(t *testing.T) {
		mtpDir := filepath.Join(t.TempDir(), "mtp", "rt")
		stub(t, filepath.Join(mtpDir, "experts.bin"), "x")
		qfn := func(extra obj) *kinds.RunConfig {
			return readRC(t, rcWith([]string{"--pack", "p", "--spec", "4", "--spec-min-p", "0.5", "--mtp", mtpDir},
				mergeObj(obj{"model_name": "qwen3.8-flash-next-iq3_xxs", "exe": "component:strata-engine"}, extra)))
		}
		for _, d := range []any{nil, "auto", "dflash2", "AUTO"} {
			extra := obj{}
			if d != nil {
				extra["drafting"] = d
			}
			for _, flag := range [][]string{{"--spec", "3"}, {"--spec-min-p", "0.6"}} {
				rc := qfn(extra)
				_, err := kinds.Derive(rc, input(nil, flag))
				refusal(t, err, flag[0], "")
				ins, _ := kinds.Inspect(rc, nil, flag)
				if !slices.Contains(ins.Warnings, kinds.WarnOverrideNotApplied) {
					t.Fatalf("drafting %v %s: warnings %q", d, flag[0], ins.Warnings)
				}
			}
		}
		for _, d := range []string{"mtp", " MTP "} {
			if _, err := kinds.Derive(qfn(obj{"drafting": d}), input(nil, []string{"--spec", "3", "--spec-min-p", "0.6"})); err != nil {
				t.Fatalf("drafting %q: %v", d, err)
			}
		}
		// drafting off: drafting.apply убирает флаги MTP (strip_mtp_flags, в том числе --spec-min-p), --spec остаётся
		for _, d := range []string{"off", " Off "} {
			if _, err := kinds.Derive(qfn(obj{"drafting": d}), input(nil, []string{"--spec", "3"})); err != nil {
				t.Fatalf("drafting %q --spec: %v", d, err)
			}
			rc := qfn(obj{"drafting": d})
			_, err := kinds.Derive(rc, input(nil, []string{"--spec", "3", "--spec-min-p", "0.6"}))
			refusal(t, err, "--spec-min-p", "")
			ins, _ := kinds.Inspect(rc, []string{"--max-context", "1024"}, []string{"--spec-min-p", "0.6"})
			if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnOverrideNotApplied}) {
				t.Fatalf("drafting %q: warnings %q", d, ins.Warnings)
			}
		}
		// drafting mtp: слой MTP должен быть на диске (mtp_ready: experts.bin в папке --mtp или mtp-q2_0.gguf рядом);
		// без него Strata выбирает DFlash2 или ничего и убирает --spec-min-p
		mtpCase := func(args []string) *kinds.RunConfig {
			return readRC(t, rcWith(args, obj{"model_name": "qwen3.8-flash-next-iq3_xxs", "drafting": "mtp"}))
		}
		base := t.TempDir()
		mac := filepath.Join(base, "mac", "rt")
		if err := os.MkdirAll(mac, 0o755); err != nil {
			t.Fatal(err)
		}
		stub(t, filepath.Join(base, "mac", "mtp-q2_0.gguf"), "x")
		gone := filepath.Join(base, "gone", "rt")
		empty := filepath.Join(base, "empty")
		if err := os.MkdirAll(empty, 0o755); err != nil {
			t.Fatal(err)
		}
		over := []string{"--spec", "3", "--spec-min-p", "0.6"}
		for _, ok := range [][]string{{"--pack", "p", "--mtp", mtpDir}, {"--pack", "p", "--mtp", mac}, {"--pack", "p"}, {"--pack", "p", "--mtp", "4"}} {
			if _, err := kinds.Derive(mtpCase(ok), input(nil, over)); err != nil {
				t.Fatalf("args %q: %v", ok, err)
			}
		}
		for _, bad := range [][]string{{"--pack", "p", "--mtp", gone}, {"--pack", "p", "--mtp", empty}, {"--pack", "p", "--mtp", `mtp\rt`},
			{"--pack", "p", "--mtp"}} { // --mtp без значения: после переопределений значением станет следующий флаг, как у _flag_value
			for _, flag := range [][]string{{"--spec", "3"}, {"--spec-min-p", "0.6"}} {
				rc := mtpCase(bad)
				_, err := kinds.Derive(rc, input(nil, flag))
				refusal(t, err, flag[0], "")
				ins, _ := kinds.Inspect(rc, []string{"--max-context", "1024"}, flag)
				if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnOverrideNotApplied}) {
					t.Fatalf("args %q %s: warnings %q", bad, flag[0], ins.Warnings)
				}
			}
		}
		// drafting mtp и "mtp": false: engine_args (serve/server.py) по draft_layer.is_off исходного конфига убирает
		// --mtp, --spec-min-p и --batch-mtp (draft_layer.strip); --spec остаётся
		offRC := func() *kinds.RunConfig {
			return readRC(t, rcWith([]string{"--pack", "p", "--mtp", mtpDir}, obj{"model_name": "qwen3.8-flash-next-iq3_xxs", "drafting": "mtp", "mtp": false}))
		}
		if _, err := kinds.Derive(offRC(), input(nil, []string{"--spec", "3"})); err != nil {
			t.Fatalf("mtp false --spec: %v", err)
		}
		for _, over := range [][]string{{"--spec-min-p", "0.6"}, {"--spec", "3", "--spec-min-p", "0.5"}} {
			rc := offRC()
			_, err := kinds.Derive(rc, input(nil, over))
			refusal(t, err, "--spec-min-p", "")
			ins, _ := kinds.Inspect(rc, []string{"--max-context", "1024"}, over)
			if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnOverrideNotApplied}) {
				t.Fatalf("mtp false %q: warnings %q", over, ins.Warnings)
			}
		}
		// без переопределений черновика ничего не проверяется
		if _, err := kinds.Derive(mtpCase([]string{"--pack", "p", "--mtp", gone}), input(nil, []string{"--kv", "fp16"})); err != nil {
			t.Fatal(err)
		}
		pv12 := []string{"--max-context", "32768", "--kv", "fp16", "--kv-resident", "24576", "--prefill", "1024",
			"--vram-reserve-mib", "600", "--expert-cache", "4000"}
		r, err := kinds.Derive(qfn(nil), input(pv12, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, with([]string{"--pack", "p", "--spec", "4", "--spec-min-p", "0.5", "--mtp", mtpDir}, pv12...))
	})
}

func mergeObj(a, b obj) obj {
	out := obj{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
