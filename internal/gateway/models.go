package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler"
)

// modelsBody — тело GET /models (v1 == false, §9.4) или GET /v1/models (v1 == true, §9.3): модели в порядке
// каталога автомата (Snapshot.Catalog, §6.8 v2), статусы по §6.8, поправки формы из shape.go. Варианты — отдельные
// элементы со свойствами и статусом имени запуска (только у имён из Snapshot.Catalog, из live, §8.4 v3). Путь,
// контекст и input_modalities — из eff(m): пока модель не перезапущена, клиент видит значения работающего процесса.
func (s *server) modelsBody(v1 bool, snap *scheduler.Snapshot, now time.Time) map[string]any {
	shape := modelsShape
	if v1 {
		shape = v1ModelsShape
	}
	live := s.live.Load()
	data := make([]any, 0, len(snap.Catalog))
	for _, d := range snap.Catalog {
		m := eff(snap, d)
		st := snap.ModelStatus(d.ID, now)
		data = append(data, s.modelItem(v1, d.ID, d.ID, m, st, snap, shape))
		if lm, ok := live.Model(d.ID); ok {
			for _, vr := range lm.Variants {
				data = append(data, s.modelItem(v1, vr.ID, d.ID, m, st, snap, shape))
			}
		}
	}
	body := map[string]any{"data": data}
	if v1 {
		body["object"] = "list"
	}
	applyShape(body, shape["_top"])
	return body
}

func (s *server) modelItem(v1 bool, id, launchID string, m config.Model, st string, snap *scheduler.Snapshot, shape map[string]fieldPatch) map[string]any {
	// status.args — ["--ctx-size", "<N>"] при m.ContextLength > 0, иначе [] (§8.4 v3): pi берёт контекст незагруженной
	// модели только оттуда; остальные аргументы запуска клиенту по-прежнему не отдаются (F2-D6).
	args := []string{}
	if m.ContextLength > 0 {
		args = []string{"--ctx-size", strconv.Itoa(m.ContextLength)}
	}
	status := map[string]any{"value": st, "args": args}
	if st == scheduler.StatusFailed {
		status["value"], status["failed"], status["exit_code"] = failedValue, true, snap.Failed[launchID].ExitCode
	}
	var item map[string]any
	if v1 {
		item = map[string]any{"id": id, "object": "model", "created": s.started.Unix(), "owned_by": "locallm", "status": status, "source": "preset"}
		if m.ContextLength > 0 {
			item["context_length"] = m.ContextLength
		}
	} else {
		item = map[string]any{"id": id, "path": m.Path, "status": status, "source": "preset"}
	}
	applyShape(item, shape[st])
	// F4-PM1, F4-PM2 (06, «Поправки к спецификации»): настоящие meta.n_ctx и input_modalities — и в /models, и в /v1/models.
	// n_ctx_train и n_embd — из заголовка файла eff(m) в кэше GGUF (§8.3), без ожидания диска.
	// ПР8: заголовок читается только у модели llama доступного рантайма; у Strata — 0 без обращения к кэшу.
	if meta, ok := item["meta"].(map[string]any); ok {
		meta["n_ctx"] = m.ContextLength
		meta["n_ctx_train"], meta["n_embd"] = int64(0), int64(0)
		if config.ReadsGGUF(m) {
			meta["n_ctx_train"], meta["n_embd"] = s.headerMeta(m.Path)
		}
	}
	if architecture, ok := item["architecture"].(map[string]any); ok {
		architecture["input_modalities"] = modalities(m)
	}
	return item
}

// eff — определение, с которым работает процесс модели (§6.8 v2): Running, если он запущен для def.ID, иначе def.
// Running очищается при остановке процесса.
func eff(snap *scheduler.Snapshot, def config.Model) config.Model {
	if snap.Running.ID != "" && snap.Running.ID == def.ID {
		return snap.Running
	}
	return def
}

// modalities — input_modalities модели: "image", если default_args рантайма или args модели содержат --mmproj или -mm
// (F4-PM2, §4.4 v3). У модели Strata — по m.Vision (§6.6 v3), без командной строки llama-server.
func modalities(m config.Model) []string {
	if m.RT.Kind == config.KindStrata {
		if m.Vision {
			return []string{"text", "image"}
		}
		return []string{"text"}
	}
	if hasImageInput(m.RT.DefaultArgs) || hasImageInput(m.Args) {
		return []string{"text", "image"}
	}
	return []string{"text"}
}

// A matching token used as another flag's value is an accepted false positive.
func hasImageInput(args []string) bool {
	for _, arg := range args {
		if arg == "--mmproj" || arg == "-mm" || strings.HasPrefix(arg, "--mmproj=") {
			return true
		}
	}
	return false
}

func (s *server) v1Models(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.modelsBody(true, s.sched.Snapshot(), time.Now()))
}

func (s *server) models(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.modelsBody(false, s.sched.Snapshot(), time.Now()))
}

// modelsLoad — POST /models/load: явное намерение, ответ сразу после публикации Snapshot (§9.4).
// 409 и 429 не возвращает никогда. Рантайм имени запуска был недоступен при сборке каталога — сразу 503
// model_load_failed с текстом отказа супервизора (§8.3 v3, H36): команда автомату не передаётся, загруженная модель
// остаётся, метка failed не ставится. Пауза проверяется раньше любого обращения к файловой системе (503 host_paused).
func (s *server) modelsLoad(w http.ResponseWriter, r *http.Request) {
	res, _, ok := s.requestModel(w, r)
	if !ok {
		return
	}
	if s.sched.Snapshot().Paused {
		writeAPIError(w, errHostPaused())
		return
	}
	if msg, refused := s.refusal(res.rt); refused {
		s.log.Warn("load refused", "model", res.launch, "runtime", res.rt.ID, "reason", config.RefusalReason)
		writeAPIError(w, errLoadFailed(scheduler.RuntimeUnavailable(res.launch, msg)))
		return
	}
	if err := s.sched.Load(res.launch); err != nil {
		writeAPIError(w, s.cmdError(res.req, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// modelsUnload — POST /models/unload: выгрузка незагруженной модели — тоже успех (снимает метку failed).
func (s *server) modelsUnload(w http.ResponseWriter, r *http.Request) {
	res, _, ok := s.requestModel(w, r)
	if !ok {
		return
	}
	if err := s.sched.Unload(res.launch); err != nil {
		writeAPIError(w, s.cmdError(res.req, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// props — GET /props (§8.3, §8.4 v3): без параметра model (после проверок тела и паузы) отвечает хост как router
// llama.cpp (200 {"role":"router","models_autoload":true}) без Lease и без обращения к процессу; на паузе — 503
// host_paused. С параметром model — только под Lease и только на загруженную модель: для поколения Strata
// (Upstream.Kind) заменяет параметр model именем запуска; для llama строка запроса передаётся как есть. Модель не
// загружена — 502 upstream_error, модели нет в конфиге — 404. Тело проходит проверки §9.1, как в apiUnload, но не пересылается.
func (s *server) props(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readBody(w, r); !ok {
		return // ответ (400 или 413) уже записан
	}
	reqModel := r.URL.Query().Get("model")
	if reqModel == "" {
		if s.sched.Snapshot().Paused {
			writeAPIError(w, errHostPaused())
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Role           string `json:"role"`
			ModelsAutoload bool   `json:"models_autoload"`
		}{Role: "router", ModelsAutoload: true})
		return
	}
	res, ok := s.resolveModel(w, r, reqModel)
	if !ok {
		return
	}
	waitCtx, cancel := context.WithTimeout(r.Context(), s.cfg.Swap.WaitTimeout) // ответ приходит сразу; ctx — на случай Halted (E15)
	lease, err := s.sched.AcquireLoaded(waitCtx, res.launch)
	cancel()
	if errors.Is(err, scheduler.ErrModelNotLoaded) {
		writeAPIError(w, errUpstreamUnreachable(reqModel, err))
		return
	}
	if err != nil {
		s.reject(w, r, reqModel, err)
		return
	}
	defer lease.Release()
	if s.afterGrant != nil {
		s.afterGrant(r)
	}
	if !lease.Valid() { // поколение Lease вышло из обслуживания (§6.9 п. 7)
		writeAPIError(w, errRetired(lease.Upstream, lease.Model))
		return
	}
	if lease.Upstream.Kind == config.KindStrata {
		r.URL.RawQuery = rewritePropsQuery(r.URL.RawQuery, res.launch)
	}
	r.Body, r.ContentLength, r.TransferEncoding = http.NoBody, 0, nil
	serveProxy(w, r, lease.Upstream)
}
