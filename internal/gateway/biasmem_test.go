package gateway

import (
	"runtime"
	"testing"
	"weak"

	"github.com/strigov/strigov-locallm/internal/config"
)

// Q7: шлюз держит стартовые настройки без каталога: после live.Store нового каталога списки смещений старта
// освобождаются, пока шлюз жив.
func TestGatewayKeepsNoStartBiasLists(t *testing.T) {
	bias := make([]byte, 64)
	w := weak.Make(&bias[0])
	cfg := &config.Config{Models: []config.Model{{ID: "a", Variants: []config.Variant{{Name: "ru", ID: "a-ru", Bias: bias, Entries: 1}}}}}
	bias = nil
	live := config.NewLive(cfg)
	cfg = nil
	h := New(live, nil, nil, nil, nil, nil)
	live.Store(&config.Config{})
	runtime.GC()
	runtime.GC()
	if w.Value() != nil {
		t.Fatal("the gateway keeps the bias list of the start catalog")
	}
	runtime.KeepAlive(h)
}
