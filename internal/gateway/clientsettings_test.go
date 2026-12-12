package gateway

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

// clientSettingsModels — a: -c 8192 и проектор (картинки), профиль a-fast с -c 2048; b без -c (контекст 0).
const clientSettingsModels = "  a:\n    path: '{models}\\a.gguf'\n    args: ['-c', '8192', '--mmproj', '{models}\\mmproj-a.gguf']\n" +
	"    profiles:\n      fast: ['-c', '2048']\n  b:\n    path: '{models}\\b.gguf'\n"

// H40 (а), AC45: GET /api/admin/client-settings с ключом администратора, с сессией по коду из трея и по ключу
// администратора — 200, no-store, key — первый ключ клиента, models совпадает с GET /v1/models по id, context_length
// (0, если нет), input_modalities и порядку; без Bearer, с ключом клиента и с неверным Bearer — 401; на паузе — 200.
// Ключей клиента два: в ответе первый, ни один не попадает в журнал.
func TestH40ClientSettings(t *testing.T) {
	const secondKey = "second-key-0123456789abcdef0123456789ab"
	twoKeys := func(s *server) { s.keys = [][]byte{[]byte(testKey), []byte(secondKey)} }
	a := newAdminStack(t, testutil.HostOptions{DefaultModel: "a", Models: clientSettingsModels,
		Stubs: []string{"a.gguf", "b.gguf", "mmproj-a.gguf"}}, fakeBackend(schedtest.New()), twoKeys)

	// Ожидаемые models — из GET /v1/models того же стенда.
	resp, raw := a.authed(http.MethodGet, "/v1/models", "")
	v1 := wantJSON(t, resp, raw, http.StatusOK)
	var want []any
	for _, it := range v1["data"].([]any) {
		m := it.(map[string]any)
		ctx, ok := m["context_length"]
		if !ok {
			ctx = float64(0)
		}
		want = append(want, map[string]any{"id": m["id"], "context_length": ctx,
			"input_modalities": m["architecture"].(map[string]any)["input_modalities"]})
	}
	explicit := []any{
		map[string]any{"id": "a", "context_length": float64(8192), "input_modalities": []any{"text", "image"}},
		map[string]any{"id": "a-fast", "context_length": float64(2048), "input_modalities": []any{"text", "image"}},
		map[string]any{"id": "b", "context_length": float64(0), "input_modalities": []any{"text"}},
	}
	if !reflect.DeepEqual(want, explicit) {
		t.Fatalf("/v1/models of the stand %v, want %v", want, explicit)
	}

	otpToken := func() string {
		resp, body := a.admin(http.MethodPost, "/api/admin/session", `{"otp":"`+a.auth.MintOTP(a.clock.Now())+`"}`, "")
		tok, _ := wantJSON(t, resp, body, http.StatusOK)["token"].(string)
		return tok
	}
	check := func(name, bearer string) {
		t.Helper()
		resp, raw := a.admin(http.MethodGet, "/api/admin/client-settings", "", bearer)
		v := wantJSON(t, resp, raw, http.StatusOK)
		wantSecurity(t, name, resp)
		if len(v) != 2 || v["key"] != testKey || !reflect.DeepEqual(v["models"], explicit) {
			t.Fatalf("%s: %s", name, raw)
		}
	}
	check("admin key", testAdminKey)
	check("session by admin key", a.login())
	check("session by tray code", otpToken())

	for name, bearer := range map[string]string{"no bearer": "", "client key": testKey, "second client key": secondKey, "wrong bearer": "x-0123456789abcdef0123456789abcdef"} {
		resp, raw := a.admin(http.MethodGet, "/api/admin/client-settings", "", bearer)
		if resp.StatusCode != http.StatusUnauthorized || strings.Contains(string(raw), testKey) || strings.Contains(string(raw), secondKey) {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
	}
	if resp, raw := a.admin(http.MethodPost, "/api/admin/client-settings", `{}`, testAdminKey); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d %s", resp.StatusCode, raw)
	}

	a.adminJSON(http.MethodPost, "/api/admin/pause", `{}`, http.StatusOK)
	check("paused", testAdminKey)

	if strings.Contains(a.logs.String(), testKey) || strings.Contains(a.logs.String(), secondKey) {
		t.Fatalf("client key in the log:\n%s", a.logs.String())
	}
}
