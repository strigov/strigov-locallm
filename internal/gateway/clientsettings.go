package gateway

import (
	"net/http"
	"time"

	"github.com/strigov/strigov-locallm/internal/control"
)

// clientModel — модель экрана «Клиенты» (§10.8 v3).
type clientModel struct {
	ID              string `json:"id"`
	ContextLength   int    `json:"context_length"`
	InputModalities any    `json:"input_modalities"`
}

// adminClientSettings — GET /api/admin/client-settings (§10.8 v3): первый ключ клиента и имена из GET /v1/models в том
// же порядке (тело строит modelsBody, без копии логики). Любая сессия администратора; пауза не влияет; no-store ставит
// admin. Тело ответа не журналируется.
func (s *server) adminClientSettings(w http.ResponseWriter, _ *http.Request, _ control.Actor) {
	key := ""
	if len(s.keys) > 0 {
		key = string(s.keys[0])
	}
	data, _ := s.modelsBody(true, s.sched.Snapshot(), time.Now())["data"].([]any)
	models := make([]clientModel, 0, len(data))
	for _, it := range data {
		item, _ := it.(map[string]any)
		id, _ := item["id"].(string)
		ctx, _ := item["context_length"].(int)
		// architecture и input_modalities у формы v1 есть всегда (shape.go, modelItem).
		mods := item["architecture"].(map[string]any)["input_modalities"]
		models = append(models, clientModel{ID: id, ContextLength: ctx, InputModalities: mods})
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "models": models})
}
