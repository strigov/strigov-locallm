package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"github.com/strigov/strigov-locallm/internal/scheduler"
)

// wsaeconnrefused — WSAECONNREFUSED (10061): порт ещё не слушает.
const wsaeconnrefused = syscall.Errno(10061)

// maxHealthBody — сколько байт тела /health читает супервизор (§6.6 v3).
const maxHealthBody = 64 << 10

// errHealthNotJSON — ответ 200 на /health без JSON (готовность по loaded, §6.6 v3).
var errHealthNotJSON = errors.New("/health answer is not JSON")

// waitReady опрашивает /health (§7.3, §6.6 v3): отказ и 503 — продолжать; 200 — готово (при loaded — только с JSON
// "loaded": true; 200 без JSON — продолжать); иное — продолжать, записав в журнал один раз. Выход процесса —
// LoadError{exited} после подтверждённой дочистки дерева (иначе ErrStopUnconfirmed); истёк ctx — остановка дерева и
// LoadError{timeout} либо ErrStopUnconfirmed.
func (s *Supervisor) waitReady(ctx context.Context, p *proc, u *url.URL, loaded bool) error {
	healthURL := u.String() + "/health"
	tick := time.NewTicker(s.pollInterval)
	defer tick.Stop()
	logged := false
	for {
		select {
		case <-p.exited:
			s.log.Error("llama-server exited during load", "model", p.model, "pid", p.pid, "gen", p.gen,
				"exit_code", p.info.Code, "tail", p.info.Tail)
			<-p.cleaned
			if p.cleanErr != nil {
				return scheduler.ErrStopUnconfirmed
			}
			return &LoadError{Reason: "exited", ExitCode: p.info.Code, Tail: p.info.Tail}
		case <-ctx.Done():
			s.log.Error("llama-server not ready within load_timeout; stopping", "model", p.model, "pid", p.pid, "gen", p.gen)
			if err := s.stopTree(context.Background(), p); err != nil {
				return err
			}
			<-p.exited
			return &LoadError{Reason: "timeout", ExitCode: p.info.Code, Tail: p.info.Tail}
		case <-tick.C:
		}
		status, ready, err := s.probeHealth(ctx, healthURL, loaded)
		switch {
		case err == nil && status == http.StatusOK && ready:
			return nil
		case err == nil && status == http.StatusOK:
			s.log.Debug("backend loading", "model", p.model)
		case err == nil && status == http.StatusServiceUnavailable:
			s.log.Debug("llama-server loading", "model", p.model)
		case err != nil && (errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaeconnrefused) || ctx.Err() != nil):
		default:
			if !logged {
				s.log.Warn("unexpected /health answer", "model", p.model, "status", status, "err", err)
				logged = true
			}
		}
	}
}

// probeHealth — GET /health; тело читается не больше 64 КиБ. ready: без loaded — ответ 200; с loaded — 200 и JSON с
// "loaded": true. 200 без JSON — ошибка errHealthNotJSON (ожидание и одно предупреждение).
func (s *Supervisor) probeHealth(ctx context.Context, healthURL string, loaded bool) (int, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := s.health.Do(req)
	if err != nil {
		return 0, false, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHealthBody))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, false, nil
	}
	if !loaded {
		return resp.StatusCode, true, nil
	}
	if err != nil {
		return resp.StatusCode, false, err
	}
	var h struct {
		Loaded bool `json:"loaded"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &h); err != nil {
		return resp.StatusCode, false, errHealthNotJSON
	}
	return resp.StatusCode, h.Loaded, nil
}
