package kinds_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// obj — run-конфиг теста: ключи JSON-объекта.
type obj = map[string]any

// writeRC пишет run-конфиг в новый временный каталог и возвращает путь файла.
func writeRC(t *testing.T, cfg obj) string {
	t.Helper()
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "strata-test.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// readRC пишет run-конфиг и читает его по п. 19 §5.5.
func readRC(t *testing.T, cfg obj) *kinds.RunConfig {
	t.Helper()
	rc, err := kinds.ReadRunConfig(writeRC(t, cfg))
	if err != nil {
		t.Fatal(err)
	}
	return rc
}

// rcWith — минимальный run-конфиг (exe, args, tokenizer) с добавленными ключами.
func rcWith(args []string, extra obj) obj {
	cfg := obj{"exe": "component:strata-engine", "tokenizer": `C:\Strata\packs\t\tokenizer`, "model_name": "test-model", "args": args}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

// derived разбирает производный конфиг результата.
func derived(t *testing.T, r kinds.Result) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(r.Config, &m); err != nil {
		t.Fatalf("derived config is not a JSON object: %v\n%s", err, r.Config)
	}
	return m
}

// field — значение ключа производного конфига, разобранное в any.
func field(t *testing.T, m map[string]json.RawMessage, key string) any {
	t.Helper()
	raw, ok := m[key]
	if !ok {
		t.Fatalf("derived config has no %q", key)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func eqArgs(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

// refusal проверяет, что err — *kinds.Refusal с ключом key (и текстом msg, если он не пуст).
func refusal(t *testing.T, err error, key, msg string) *kinds.Refusal {
	t.Helper()
	var r *kinds.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("want refusal with key %q, got %v", key, err)
	}
	if r.Key != key {
		t.Fatalf("refusal key %q, want %q (%s)", r.Key, key, r.Message)
	}
	if msg != "" && r.Message != msg {
		t.Fatalf("refusal message %q, want %q", r.Message, msg)
	}
	if r.Error() != r.Message {
		t.Fatalf("Error() %q differs from Message %q", r.Error(), r.Message)
	}
	return r
}

func input(model, profile []string) kinds.Input {
	return kinds.Input{Name: "qwen4", Port: 18081, EngineLog: `C:\logs\strata-m-7177656e34.engine.log`, ModelArgs: model, ProfileArgs: profile}
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v\n%s", link, target, err, out)
	}
}

var canonical = config.Canonical

func stub(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sprintf(format string, a ...any) string { return fmt.Sprintf(format, a...) }
