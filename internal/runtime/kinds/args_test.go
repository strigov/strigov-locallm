package kinds_test

import (
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// manualCase — случай ручных флагов U4 (а)–(е): args, user_args, args_written (nil — ключа нет) и ожидаемая основа.
type manualCase struct {
	name                string
	args, user, written []string
	wantBase            []string
	wantInstall         []string // результат capture/merge установки, если он намеренно отличается (U4 (е))
}

func (c manualCase) cfg() obj {
	extra := obj{}
	if c.user != nil {
		extra["user_args"] = c.user
	}
	if c.written != nil {
		extra["args_written"] = c.written
	}
	return rcWith(c.args, extra)
}

var gen = []string{"--pack", `C:\Strata\packs\p`, "--expert-cache", "auto"}

func with(base []string, more ...string) []string {
	return append(append([]string{}, base...), more...)
}

// manualCases — U4 (а)–(е) §15.2; ими же пользуется сверка с установками (TestU4MatchesInstall).
var manualCases = []manualCase{
	{
		name:    "а",
		args:    with(gen, "--prefill", "4096", "--kv", "int8"),
		written: with(gen, "--prefill", "2048", "--kv", "int8"),
		user:    []string{"--prefill", "1024"},
		// --prefill изменён вручную в args после args_written: ручным становится 4096, он заменяет 1024 из user_args
		wantBase: with(gen, "--kv", "int8", "--prefill", "4096"),
	},
	{
		name:     "б",
		args:     with(gen, "--kv", "int8"),
		written:  with(gen, "--spec", "2", "--kv", "int8"),
		user:     []string{"--spec", "2"},
		wantBase: with(gen, "--kv", "int8"),
	},
	{
		name:     "в",
		args:     with(gen, "--prefill", "4096"),
		user:     []string{"--prefill", "1024"},
		wantBase: with(gen, "--prefill", "1024"),
	},
	{
		name:     "д",
		args:     with(gen, "--prefill 2048", "--kv", "int8"),
		written:  with(gen, "--prefill 2048", "--kv", "int8"),
		user:     []string{"--prefill", "1024"},
		wantBase: with(gen, "--kv", "int8", "--prefill", "2048"),
	},
	{
		name:        "е",
		args:        with(gen, "--kv", "fp16"),
		user:        []string{"--kv=int8"},
		wantBase:    with(gen, "--kv", "int8"),
		wantInstall: with(gen, "--kv", "fp16", "--kv=int8"),
	},
	{
		name:     "е args_written",
		args:     with(gen, "--kv=int8"),
		written:  with(gen, "--kv", "fp16"),
		wantBase: with(gen, "--kv", "int8"),
	},
	{
		name:     "flag before value kept",
		args:     with(gen, "--ple-io", "--prefill=512", "--kv", "int8"),
		user:     []string{"--vram-reserve-mib", "0", "--cvec-mode", "a", "b"},
		wantBase: with(gen, "--ple-io", "--prefill=512", "--kv", "int8", "--vram-reserve-mib", "0", "--cvec-mode", "a", "b"),
	},
}

// U4 (а)–(е) §15.2: ручные флаги (AC35, AC40, AC42).
func TestU4ManualFlags(t *testing.T) {
	for _, c := range manualCases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := kinds.Base(readRC(t, c.cfg()))
			eqArgs(t, "base", got, c.wantBase)
		})
	}
	t.Run("г", func(t *testing.T) {
		// (г): переопределение модели --prefill 8192 перекрывает ручное значение (а)
		r, err := kinds.Derive(readRC(t, manualCases[0].cfg()), input([]string{"--prefill", "8192"}, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, with(gen, "--kv", "int8", "--prefill", "8192"))
		if strings.Count(strings.Join(r.Args, " "), "--prefill") != 1 {
			t.Fatalf("args %q", r.Args)
		}
	})
	t.Run("е one group", func(t *testing.T) {
		// AC42: в производном конфиге одна группа --kv int8
		r, err := kinds.Derive(readRC(t, manualCases[4].cfg()), input(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, with(gen, "--kv", "int8"))
		m := derived(t, r)
		if _, ok := m["user_args"]; ok {
			t.Fatal("user_args left")
		}
	})
}

// Разбиение записей одним элементом (split_joined_args, Terminal 0.1.75.2).
func TestSplitJoined(t *testing.T) {
	for _, tc := range []struct{ in, want []string }{
		{[]string{"--batch 4", "--slots=2", "--x  y z"}, []string{"--batch", "4", "--slots", "2", "--x", "y z"}},
		{[]string{"--a", "--b=1"}, []string{"--a", "--b=1"}},
		{[]string{"--a", "1", "--b=1"}, []string{"--a", "1", "--b", "1"}},
		{[]string{"--=1", "-b 2", "--c= 3", "--d ", "--e="}, []string{"--=1", "-b 2", "--c= 3", "--d ", "--e="}},
		{[]string{"value first", "--a=1"}, []string{"value first", "--a", "1"}},
		// пробельные символы Unicode, как \s и str.strip Python (неразрывный пробел из форматированного текста)
		{[]string{"--batch 4", "--kv　int8", "--x y "}, []string{"--batch", "4", "--kv", "int8", "--x", "y"}},
		{[]string{"--z​1"}, []string{"--z​1"}},
	} {
		eqArgs(t, "split", kinds.SplitJoined(tc.in), tc.want)
	}
}
