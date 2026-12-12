package kinds_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

var baseU5 = []string{"--pack", "p", "--prefill", "4096", "--kv", "int8", "--spec", "2"}

// U5 §15.2: переопределения §6.4.
func TestU5Overrides(t *testing.T) {
	rc := func() *kinds.RunConfig { return readRC(t, rcWith(baseU5, obj{"drafting": "off"})) }
	for _, tc := range []struct {
		name           string
		model, profile []string
		want, over     []string
	}{
		{"replace", []string{"--prefill", "8192"}, nil,
			[]string{"--pack", "p", "--kv", "int8", "--spec", "2", "--prefill", "8192"}, []string{"--prefill"}},
		{"add", []string{"--expert-cache", "4000"}, nil,
			[]string{"--pack", "p", "--prefill", "4096", "--kv", "int8", "--spec", "2", "--expert-cache", "4000"}, []string{"--expert-cache"}},
		{"flag without value", []string{"--no-warmup"}, nil,
			with(baseU5, "--no-warmup"), []string{"--no-warmup"}},
		{"several values", []string{"--control-vector-layer-range", "4", "44"}, nil,
			with(baseU5, "--control-vector-layer-range", "4", "44"), []string{"--control-vector-layer-range"}},
		{"model then profile", []string{"--kv", "fp16", "--prefill", "1024"}, []string{"--kv", "q8", "--vram-reserve-mib", "600"},
			[]string{"--pack", "p", "--spec", "2", "--prefill", "1024", "--kv", "q8", "--vram-reserve-mib", "600"},
			[]string{"--kv", "--prefill", "--vram-reserve-mib"}},
		{"profile only", nil, []string{"--spec", "3"},
			[]string{"--pack", "p", "--prefill", "4096", "--kv", "int8", "--spec", "3"}, []string{"--spec"}},
		{"replaces every group of the flag", []string{"--kv", "fp16"}, nil,
			[]string{"--pack", "p", "--prefill", "4096", "--spec", "2", "--kv", "fp16"}, []string{"--kv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := kinds.Derive(rc(), input(tc.model, tc.profile))
			if err != nil {
				t.Fatal(err)
			}
			eqArgs(t, "args", r.Args, tc.want)
			eqArgs(t, "overridden", r.Overridden, tc.over)
		})
	}
	t.Run("two base groups of one flag", func(t *testing.T) {
		r, err := kinds.Derive(readRC(t, rcWith([]string{"--x", "1", "--kv", "a", "--x", "2"}, nil)), input([]string{"--x", "3"}, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, []string{"--kv", "a", "--x", "3"})
	})
	t.Run("list starting with a value", func(t *testing.T) {
		for _, bad := range [][]string{{"8192"}, {"8192", "--prefill"}} {
			if _, err := kinds.Derive(rc(), input(bad, nil)); err == nil || !strings.Contains(err.Error(), "must start with a flag") {
				t.Fatalf("model %q: err %v", bad, err)
			}
			if _, err := kinds.Derive(rc(), input(nil, bad)); err == nil || !strings.Contains(err.Error(), "must start with a flag") {
				t.Fatalf("profile %q: err %v", bad, err)
			}
			if _, err := kinds.Inspect(rc(), bad, nil); err == nil {
				t.Fatalf("Inspect accepted %q", bad)
			}
		}
	})
	t.Run("joined element", func(t *testing.T) {
		for _, bad := range [][]string{{"--kv int8"}, {"--kv=int8"}} {
			if _, err := kinds.Derive(rc(), input(bad, nil)); err == nil {
				t.Fatalf("model %q accepted", bad)
			}
		}
	})
}

// U6 §15.2: контекст и картинки из run-конфига.
func TestU6ContextAndVision(t *testing.T) {
	args := []string{"--pack", "p", "--max-context", "65536", "--kv", "int8", "--max-context", "98304"}
	t.Run("context from run config", func(t *testing.T) {
		ins, err := kinds.Inspect(readRC(t, rcWith(args, nil)), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if ins.ContextLength != 98304 || ins.Vision || !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnContextNotPinned}) {
			t.Fatalf("inspection %+v", ins)
		}
	})
	t.Run("no flag", func(t *testing.T) {
		ins, err := kinds.Inspect(readRC(t, rcWith([]string{"--pack", "p"}, nil)), nil, nil)
		if err != nil || ins.ContextLength != 0 || !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnContextNotPinned}) {
			t.Fatalf("inspection %+v %v", ins, err)
		}
	})
	t.Run("model pins context", func(t *testing.T) {
		rc := readRC(t, rcWith(args, nil))
		ins, err := kinds.Inspect(rc, []string{"--max-context", "262144"}, nil)
		if err != nil || ins.ContextLength != 262144 || len(ins.Warnings) != 0 {
			t.Fatalf("inspection %+v %v", ins, err)
		}
		ins, err = kinds.Inspect(rc, []string{"--max-context", "262144"}, []string{"--max-context", "131072"})
		if err != nil || ins.ContextLength != 131072 || len(ins.Warnings) != 0 {
			t.Fatalf("profile: inspection %+v %v", ins, err)
		}
		ins, err = kinds.Inspect(rc, nil, []string{"--max-context", "409600"})
		if err != nil || ins.ContextLength != 409600 || len(ins.Warnings) != 0 {
			t.Fatalf("profile only: inspection %+v %v", ins, err)
		}
	})
	t.Run("only the last group counts", func(t *testing.T) {
		ins, err := kinds.Inspect(readRC(t, rcWith([]string{"--max-context", "abc", "--kv", "int8", "--max-context", "65536"}, nil)), nil, nil)
		if err != nil || ins.ContextLength != 65536 {
			t.Fatalf("inspection %+v %v", ins, err)
		}
		if _, err := kinds.Inspect(readRC(t, rcWith([]string{"--max-context", "65536", "--max-context", "abc"}, nil)), nil, nil); err == nil {
			t.Fatal("last --max-context abc accepted")
		}
	})
	t.Run("not an integer", func(t *testing.T) {
		for _, v := range []string{"abc", "128k", "1.5", "0", "-1", ""} {
			if _, err := kinds.Inspect(readRC(t, rcWith([]string{"--max-context", v}, nil)), nil, nil); err == nil ||
				!strings.Contains(err.Error(), "--max-context") {
				t.Fatalf("run config --max-context %q: err %v", v, err)
			}
			if _, err := kinds.Derive(readRC(t, rcWith(args, nil)), input([]string{"--max-context", v}, nil)); err == nil {
				t.Fatalf("model --max-context %q accepted", v)
			}
		}
		if _, err := kinds.Inspect(readRC(t, rcWith([]string{"--max-context"}, nil)), nil, nil); err == nil {
			t.Fatal("--max-context without value accepted")
		}
	})
	t.Run("model value survives run config change", func(t *testing.T) {
		path := writeRC(t, rcWith(args, nil))
		model := []string{"--max-context", "262144"}
		for _, run := range []string{"131072", "409600"} {
			data := rcWith([]string{"--pack", "p", "--max-context", run}, nil)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			p := writeRC(t, data)
			rc, err := kinds.ReadRunConfig(p)
			if err != nil {
				t.Fatal(err)
			}
			path = p
			r, err := kinds.Derive(rc, input(model, nil))
			if err != nil {
				t.Fatal(err)
			}
			eqArgs(t, "args", r.Args, []string{"--pack", "p", "--max-context", "262144"})
			if r.ContextLength != 262144 {
				t.Fatalf("context %d", r.ContextLength)
			}
		}
	})
	t.Run("vision", func(t *testing.T) {
		for _, tc := range []struct {
			v    any
			want bool
		}{
			{obj{"gpu": false, "exe": "strata-vision.exe"}, true},
			{obj{}, true},
			{nil, false},
			{true, false},
			{"x", false},
		} {
			extra := obj{}
			if tc.v != nil {
				extra["vision"] = tc.v
			}
			cfg := rcWith([]string{"--pack", "p"}, extra)
			if tc.v == nil {
				cfg["vision"] = nil
			}
			ins, err := kinds.Inspect(readRC(t, cfg), nil, nil)
			if err != nil || ins.Vision != tc.want {
				t.Fatalf("vision %v: %+v %v", tc.v, ins, err)
			}
			r, err := kinds.Derive(readRC(t, cfg), input(nil, nil))
			if err != nil || r.Vision != tc.want {
				t.Fatalf("Derive vision %v: %v %v", tc.v, r.Vision, err)
			}
		}
		ins, _ := kinds.Inspect(readRC(t, rcWith([]string{"--pack", "p"}, nil)), nil, nil)
		if ins.Vision {
			t.Fatal("no vision section: Vision true")
		}
	})
}
