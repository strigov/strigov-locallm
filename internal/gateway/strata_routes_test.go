package gateway

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
)

// kindBackend — schedtest.Backend, у Upstream которого вид поколения из m.RT.Kind, как у супервизора (§4.4 v3).
type kindBackend struct{ *schedtest.Backend }

func (b kindBackend) Start(ctx context.Context, m config.Model) (*scheduler.Upstream, error) {
	up, err := b.Backend.Start(ctx, m)
	if up != nil {
		up.Kind = m.RT.Kind
		if m.RT.Kind == config.KindStrata {
			up.ContextLength = m.ContextLength
			up.Vision = m.Vision
		}
	}
	return up, err
}

// pathLog — пути запросов, дошедших до «рантайма».
type pathLog struct {
	mu    sync.Mutex
	paths []string
}

func (l *pathLog) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.paths = append(l.paths, r.URL.Path)
		l.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
}

func (l *pathLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.paths
	l.paths = nil
	return out
}

// strataCatalog — каталог: s — модель рантайма strata, l — модель рантайма llama.
func strataCatalog() *config.Config {
	cfg := schedtest.Config("s", "l")
	cfg.Models[0].RT = config.RuntimeSpec{ID: "st", Kind: config.KindStrata, Dir: `C:\Strata`, Available: true}
	cfg.Models[1].RT = config.LlamaRuntimeSpec(`C:\fake\llama-server.exe`, nil)
	return cfg
}

// §8.3 v3: клиентские маршруты Strata — список разрешений; проверка по применённому каталогу до Lease и по виду
// поколения (Lease.Upstream.Kind) после Lease; отказ — 404 not_found, Lease отпущен, рантайм ничего не получает.
func TestStrataRouteAllowlist(t *testing.T) {
	cfg := strataCatalog()
	b := kindBackend{schedtest.New()}
	rec := map[string]*pathLog{"s": {}, "l": {}}
	b.SetPlan("s", schedtest.Plan{Handler: rec["s"].handler()})
	b.SetPlan("l", schedtest.Plan{Handler: rec["l"].handler()})
	st := newStack(t, cfg, b, b.Backend)
	forbidden := []string{"/v1/unload", "/v1/load", "/v1/vram", "/v1/images/generations", "/v1/completions", "/v1/embeddings",
		"/v1/responsesx", "/v1/messages/batches", "/v1/chat/completions/x", "/v1/chat"}
	allowed := []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/responses",
		"/v1/responses/resp_1", "/v1/responses/resp_1/cancel"}
	refused := func(t *testing.T, model, path string) {
		t.Helper()
		resp, body := st.authed(http.MethodPost, path, `{"model":"`+model+`"}`)
		e := wantError(t, resp, body, http.StatusNotFound, "not_found", "invalid_request_error")
		if e["message"] != "no route for POST "+path {
			t.Fatalf("%s: message %v", path, e["message"])
		}
	}
	passed := func(t *testing.T, model, path string) {
		t.Helper()
		resp, body := st.authed(http.MethodPost, path, `{"model":"`+model+`"}`)
		if resp.StatusCode != http.StatusOK || string(body) != `{"ok":true}` {
			t.Fatalf("%s %s: %d %s", model, path, resp.StatusCode, body)
		}
	}
	inflightZero := func(t *testing.T) {
		t.Helper()
		schedtest.Eventually(t, 2*time.Second, func() bool { return st.sched.Snapshot().Inflight == 0 })
	}

	t.Run("catalog before Lease", func(t *testing.T) {
		for _, p := range forbidden {
			refused(t, "s", p)
		}
		if starts := b.Starts(); len(starts) != 0 {
			t.Fatalf("the scheduler loaded %q", starts)
		}
		if got := rec["s"].take(); got != nil {
			t.Fatalf("strata runtime received %q", got)
		}
		for _, p := range allowed {
			passed(t, "s", p)
		}
		if got := rec["s"].take(); !slices.Equal(got, allowed) {
			t.Fatalf("strata runtime received %q, want %q", got, allowed)
		}
		inflightZero(t)
	})
	t.Run("llama passes every POST /v1", func(t *testing.T) {
		for _, p := range forbidden {
			passed(t, "l", p)
		}
		if got := rec["l"].take(); !slices.Equal(got, forbidden) {
			t.Fatalf("llama runtime received %q, want %q", got, forbidden)
		}
		if got := rec["s"].take(); got != nil {
			t.Fatalf("strata runtime received %q", got)
		}
	})
	t.Run("generation kind after Lease", func(t *testing.T) {
		passed(t, "s", "/v1/chat/completions")
		rec["s"].take()
		starts := b.Starts()
		// Перепривязка s к llama в применённом каталоге; автомат по-прежнему держит процесс Strata (RC5).
		rebound := strataCatalog()
		rebound.Models[0].RT = config.LlamaRuntimeSpec(`C:\fake\llama-server.exe`, nil)
		st.live.Store(rebound)
		for _, p := range forbidden {
			refused(t, "s", p)
			inflightZero(t)
		}
		if got := rec["s"].take(); got != nil {
			t.Fatalf("strata generation received %q", got)
		}
		if snap := st.sched.Snapshot(); snap.Current != "s" || !slices.Equal(b.Starts(), starts) {
			t.Fatalf("current %q, starts %q (before %q)", snap.Current, b.Starts(), starts)
		}
		passed(t, "s", "/v1/chat/completions")
		if got := rec["s"].take(); !slices.Equal(got, []string{"/v1/chat/completions"}) {
			t.Fatalf("strata generation received %q", got)
		}
		inflightZero(t)
	})
	t.Run("empty kind is llama", func(t *testing.T) {
		plain := schedtest.New() // Upstream без Kind, модель без RT
		var got pathLog
		plain.SetPlan("a", schedtest.Plan{Handler: got.handler()})
		st := newStack(t, schedtest.Config("a"), plain, plain)
		if resp, body := st.authed(http.MethodPost, "/v1/unload", `{"model":"a"}`); resp.StatusCode != http.StatusOK {
			t.Fatalf("/v1/unload: %d %s", resp.StatusCode, body)
		}
		if p := got.take(); !slices.Equal(p, []string{"/v1/unload"}) {
			t.Fatalf("runtime received %q", p)
		}
	})
}
