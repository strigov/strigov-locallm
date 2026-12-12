package kinds_test

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// П. 19 §5.5: run-конфиг — абсолютный путь существующего файла .json не больше 1 МиБ, объект с exe, args, tokenizer.
func TestRunConfigRule19(t *testing.T) {
	ok := rcWith([]string{"--pack", "p"}, nil)
	if _, err := kinds.ReadRunConfig(writeRC(t, ok)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, text string) string {
		p := dir + `\` + name
		stub(t, p, text)
		return p
	}
	for _, tc := range []struct{ name, path, want string }{
		{"relative", `install\strata-x.json`, "path: must be an absolute path"},
		{"missing", dir + `\none.json`, "path: file does not exist"},
		{"folder", dir, "path: not a file"},
		{"extension", write("x.txt", `{}`), "path: must be a .json file"},
		{"too large", write("big.json", `{"exe":"a","args":[],"tokenizer":"t","pad":"`+strings.Repeat("x", 1<<20)+`"}`), "path: file is larger than 1 MiB"},
		{"not json", write("bad.json", `{"exe": "secret-value",`), "path: not a JSON object"},
		{"array", write("arr.json", `["secret-value"]`), "path: not a JSON object"},
		{"exe missing", write("e1.json", `{"args":[],"tokenizer":"t"}`), "exe: required string"},
		{"exe not string", write("e2.json", `{"exe":["secret-value"],"args":[],"tokenizer":"t"}`), "exe: required string"},
		{"args missing", write("a1.json", `{"exe":"e","tokenizer":"t"}`), "args: required list of strings"},
		{"args not strings", write("a2.json", `{"exe":"e","args":["--kv",8],"tokenizer":"t"}`), "args: required list of strings"},
		{"tokenizer", write("t1.json", `{"exe":"e","args":[],"tokenizer":5}`), "tokenizer: required string"},
		{"invalid UTF-8", write("u.json", "{\"exe\":\"e\",\"args\":[],\"tokenizer\":\"secret-value\xff\"}"), "path: not valid UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := kinds.ReadRunConfig(tc.path)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Fatalf("error shows file content: %v", err)
			}
		})
	}
	// BOM в начале (Блокнот) допустим: сервер читает файл как utf-8-sig
	if _, err := kinds.ReadRunConfig(write("bom.json", "\ufeff"+`{"exe":"e","args":[],"tokenizer":"t"}`)); err != nil {
		t.Fatalf("BOM: %v", err)
	}
}

// U4 §15.2 (AC19): каждая строка обеих таблиц §6.3.
func TestU4DerivedConfig(t *testing.T) {
	args := []string{"--pack", `C:\Strata\packs\p`, "--batch", "4", "--slots", "2", "--batch-groups", "auto", "--parallel", "3",
		"--max-context", "65536", "--kv", "int8"}
	full := rcWith(args, obj{
		"user_args":    []string{"--max-context", "131072"},
		"args_written": args,
		"host":         "0.0.0.0", "port": 8080, "open_browser": true, "log": `C:\Strata\install\strata-test.log`,
		"api_key": "k1", "api_keys": []string{"k2"}, "telemetry_read_key": "k3",
		"cors_origins": []string{"*"}, "trusted_origins": []string{"http://x"}, "allowed_hosts": []string{"*"},
		"aliases": []string{"a", "b"}, "strict_model": true,
		"idle_unload_s": 60, "lazy_load": true, "min_free_vram_mib": 100,
		"before_load": "cmd /c x", "before_load_timeout_s": 5, "before_load_strict": true, "before_load_ignore_failure": true,
		"mcp_servers": obj{"a": obj{"command": "x.exe"}}, "mcpServers": obj{"b": obj{"command": "y.exe"}}, "mcp": obj{"timeout_s": 1},
		"slot_save_path": `C:\slots`, "api_monitor": true,
		"parallel": 4, "replicas": 1, "layer_split": "auto", "gpu_order": "as_given", "gpu": 0,
		"API_KEY": "k4", "Before_Load": "cmd", "McpServers": obj{},
		"custom_unknown": obj{"nested": []any{1.0, "two", obj{"three": true}}},
	})
	path := writeRC(t, full)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := kinds.ReadRunConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := kinds.Derive(rc, input([]string{"--max-context", "262144"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	m := derived(t, r)
	wantArgs := []string{"--pack", `C:\Strata\packs\p`, "--kv", "int8", "--max-context", "262144"}
	eqArgs(t, "result args", r.Args, wantArgs)
	if got := field(t, m, "args"); !reflect.DeepEqual(got, []any{"--pack", `C:\Strata\packs\p`, "--kv", "int8", "--max-context", "262144"}) {
		t.Fatalf("derived args %v", got)
	}
	t.Run("args, user_args and args_written", func(t *testing.T) {
		for _, k := range []string{"user_args", "args_written"} {
			if _, ok := m[k]; ok {
				t.Fatalf("%s left in the derived config", k)
			}
		}
	})
	t.Run("host and port", func(t *testing.T) {
		if field(t, m, "host") != "127.0.0.1" || field(t, m, "port") != 18081.0 {
			t.Fatalf("host %v port %v", m["host"], m["port"])
		}
	})
	t.Run("open_browser", func(t *testing.T) {
		if field(t, m, "open_browser") != false {
			t.Fatalf("open_browser %s", m["open_browser"])
		}
	})
	t.Run("log", func(t *testing.T) {
		if field(t, m, "log") != `C:\logs\strata-m-7177656e34.engine.log` {
			t.Fatalf("log %s", m["log"])
		}
	})
	t.Run("aliases", func(t *testing.T) {
		if got := field(t, m, "aliases"); !reflect.DeepEqual(got, []any{"qwen4"}) {
			t.Fatalf("aliases %v", got)
		}
	})
	t.Run("removed keys", func(t *testing.T) {
		for _, k := range []string{"api_key", "api_keys", "telemetry_read_key", "cors_origins", "trusted_origins", "allowed_hosts",
			"strict_model", "idle_unload_s", "lazy_load", "min_free_vram_mib", "before_load", "before_load_timeout_s",
			"before_load_strict", "before_load_ignore_failure", "mcp_servers", "mcpServers", "mcp", "slot_save_path", "api_monitor",
			"parallel", "replicas", "layer_split", "gpu_order", "API_KEY", "Before_Load", "McpServers"} {
			if _, ok := m[k]; ok {
				t.Errorf("%s left in the derived config", k)
			}
		}
	})
	t.Run("gpu and unknown keys kept", func(t *testing.T) {
		if field(t, m, "gpu") != 0.0 {
			t.Fatalf("gpu %s", m["gpu"])
		}
		if got := field(t, m, "custom_unknown"); !reflect.DeepEqual(got, map[string]any{"nested": []any{1.0, "two", map[string]any{"three": true}}}) {
			t.Fatalf("custom_unknown %v", got)
		}
		for k, v := range map[string]any{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "test-model"} {
			if field(t, m, k) != v {
				t.Fatalf("%s = %s", k, m[k])
			}
		}
	})
	t.Run("dropped and overridden", func(t *testing.T) {
		eqArgs(t, "overridden", r.Overridden, []string{"--max-context"})
		wantDropped := []string{"API_KEY", "Before_Load", "McpServers", "allowed_hosts", "api_key", "api_keys", "api_monitor",
			"args_written", "before_load", "before_load_ignore_failure", "before_load_strict", "before_load_timeout_s",
			"cors_origins", "gpu_order", "idle_unload_s", "layer_split", "lazy_load", "mcp", "mcpServers", "mcp_servers",
			"min_free_vram_mib", "parallel", "replicas", "slot_save_path", "strict_model", "telemetry_read_key",
			"trusted_origins", "user_args", "--batch", "--slots", "--batch-groups", "--parallel"}
		eqArgs(t, "dropped", r.Dropped, wantDropped)
		if r.ContextLength != 262144 || r.Vision {
			t.Fatalf("context %d vision %v", r.ContextLength, r.Vision)
		}
	})
	t.Run("source file unchanged", func(t *testing.T) {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("run config changed: %v", err)
		}
	})
	t.Run("gpu forms with one card", func(t *testing.T) {
		for _, g := range []any{0, []any{0.0}, "0", "1", nil} {
			cfg := rcWith([]string{"--pack", "p"}, obj{"gpu": g})
			r, err := kinds.Derive(readRC(t, cfg), input(nil, nil))
			if err != nil {
				t.Fatalf("gpu %v: %v", g, err)
			}
			var want any = g
			if n, ok := g.(int); ok {
				want = float64(n)
			}
			if got := field(t, derived(t, r), "gpu"); !reflect.DeepEqual(got, want) {
				t.Fatalf("gpu %v kept as %v", g, got)
			}
		}
	})
	t.Run("replicas null and 0 removed", func(t *testing.T) {
		for _, v := range []any{nil, 0, 1} {
			r, err := kinds.Derive(readRC(t, rcWith([]string{"--pack", "p"}, obj{"replicas": v})), input(nil, nil))
			if err != nil {
				t.Fatalf("replicas %v: %v", v, err)
			}
			if _, ok := derived(t, r)["replicas"]; ok {
				t.Fatalf("replicas %v kept", v)
			}
		}
	})
	t.Run("one-element forms removed", func(t *testing.T) {
		// "--batch 4", "--slots=2", "--parallel 2" одним элементом в args и в user_args удаляются, как раздельные
		cfg := rcWith([]string{"--pack", "p", "--batch 4", "--slots=2", "--parallel 2", "--kv", "int8"},
			obj{"user_args": []string{"--batch 4", "--slots=2", "--parallel 2"}, "parallel": 2})
		r, err := kinds.Derive(readRC(t, cfg), input(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, []string{"--pack", "p", "--kv", "int8"})
		for _, s := range []string{"user_args", "args_written", `"parallel"`, "--batch", "--slots", "--batch-groups", "--parallel"} {
			if bytes.Contains(r.Config, []byte(s)) {
				t.Fatalf("derived config contains %s:\n%s", s, r.Config)
			}
		}
		eqArgs(t, "dropped", r.Dropped, []string{"parallel", "user_args", "--batch", "--slots", "--parallel"})
	})
	t.Run("one-element form with a no-break space removed", func(t *testing.T) {
		cfg := rcWith([]string{"--pack", "p", "--batch 4", "--kv", "int8"}, obj{"user_args": []string{"--slots 2"}})
		r, err := kinds.Derive(readRC(t, cfg), input(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, []string{"--pack", "p", "--kv", "int8"})
		eqArgs(t, "dropped", r.Dropped, []string{"user_args", "--batch", "--slots"})
	})
	t.Run("batch groups and parallel group removed", func(t *testing.T) {
		cfg := rcWith([]string{"--pack", "p", "--batch-groups", "auto", "--parallel", "3", "--prefill", "4096"}, nil)
		r, err := kinds.Derive(readRC(t, cfg), input(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		eqArgs(t, "args", r.Args, []string{"--pack", "p", "--prefill", "4096"})
		eqArgs(t, "dropped", r.Dropped, []string{"--batch-groups", "--parallel"})
	})
	t.Run("parallel flags in model args refused", func(t *testing.T) {
		_, err := kinds.Derive(readRC(t, rcWith([]string{"--pack", "p"}, nil)), input([]string{"--batch", "4"}, nil))
		if err == nil || !strings.Contains(err.Error(), "--batch") {
			t.Fatalf("err %v", err)
		}
	})
}
