package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/strigov/strigov-locallm/internal/config"
)

// strataRoute — путь POST /v1/* из списка разрешений для рантайма strata (§8.3 v3): чат, сообщения Anthropic, подсчёт
// токенов и Responses API с путями под /v1/responses/. Служебные операции сервера Strata (/v1/load, /v1/unload,
// /v1/vram) и всё вне списка — нет. Проверяются и декодированный, и исходный (экранированный) путь.
func strataRoute(r *http.Request) bool {
	return strataPath(r.URL.Path) && strataPath(r.URL.EscapedPath())
}

func strataPath(p string) bool {
	switch p {
	case "/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/responses":
		return true
	}
	return strings.HasPrefix(p, "/v1/responses/") && len(p) > len("/v1/responses/")
}

// routeAllowed — маршрут разрешён для вида kind ("" — llama): для llama — любой POST /v1/*, для strata — список §8.3.
func routeAllowed(kind string, r *http.Request) bool {
	return kind != config.KindStrata || strataRoute(r)
}

// v1Proxy — POST /v1/{путь} (§9.3): ожидание Lease с бюджетом wait_timeout, затем прокси с контекстом запроса.
// Пока Lease нет, клиенту не отправляется ни байта.
func (s *server) v1Proxy(w http.ResponseWriter, r *http.Request) {
	res, body, ok := s.requestModel(w, r)
	if !ok {
		return
	}
	// §8.3 v3, проверка 1: вид рантайма имени в применённом каталоге, до Lease — автомат не вызывается.
	if !routeAllowed(res.rt.Kind, r) {
		writeAPIError(w, errNotFound(r.Method, r.URL.Path))
		return
	}
	waitCtx, cancel := context.WithTimeout(r.Context(), s.cfg.Swap.WaitTimeout) // только для ожидания (§6.9 п. 1)
	lease, err := s.sched.Acquire(waitCtx, res.launch, false)
	cancel()
	if err != nil {
		s.reject(w, r, res.req, err)
		return
	}
	defer lease.Release()
	noteWait(r, lease.Waited)
	if s.afterGrant != nil {
		s.afterGrant(r)
	}
	if !lease.Valid() { // поколение Lease вышло из обслуживания (§6.9 п. 7)
		writeAPIError(w, errRetired(lease.Upstream, lease.Model))
		return
	}
	// §8.3 v3, проверка 2: вид процесса поколения (каталог мог разойтись с ним, RC5); Lease отпускается defer.
	if !routeAllowed(lease.Upstream.Kind, r) {
		writeAPIError(w, errNotFound(r.Method, r.URL.Path))
		return
	}
	if res.variant {
		liveCfg := s.live.Load()
		m, v, known := liveCfg.Resolve(res.req)
		if !known || v == nil || m.ID != res.launch {
			writeAPIError(w, errModelNotFound(res.req, liveCfg.ClientIDs()))
			return
		}
		if v.Bias == nil {
			writeAPIError(w, errVariantUnavailable(v.ID, m.RT.ID))
			return
		}
		rewritten, err := rewriteVariantBody(body, m.ID, lease.Upstream.Kind == config.KindStrata, v.Bias)
		if err != nil {
			writeAPIError(w, errInvalidRequest())
			return
		}
		body = rewritten
		r.Header.Del("Content-Length")
	}
	r.Body = io.NopCloser(bytes.NewReader(body)) // для имени запуска — исходные байты (§9.3 п. 4); для варианта — переписанное тело
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	w.Header().Set("X-Locallm-Wait-Ms", strconv.FormatInt(lease.Waited.Milliseconds(), 10))
	serveProxy(w, r, lease.Upstream)
}
