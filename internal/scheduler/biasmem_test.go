package scheduler_test

import (
	"runtime"
	"testing"
	"weak"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
)

// withBias — каталог a, b; у a вариант со списком смещений (64 байта: не в блоке мелких объектов) и слабый указатель
// на этот список.
func withBias() (*config.Config, weak.Pointer[byte]) {
	cfg := schedtest.Config("a", "b")
	bias := make([]byte, 64)
	cfg.Models[0].Variants = []config.Variant{{Name: "ru", ID: "a-ru", Bias: bias, Entries: 1}}
	return cfg, weak.Make(&bias[0])
}

// Q7: автомат не видит вариантов (§4.4) и не держит стартовый Config: после смены каталога списки старта
// освобождаются, пока автомат жив.
func TestNewHoldsNoBiasLists(t *testing.T) {
	cfg, w := withBias()
	s := scheduler.New(cfg, schedtest.New(), schedtest.NewProbe(900), scheduler.Init{}, nil, nil)
	cfg = nil
	runtime.GC()
	runtime.GC()
	if w.Value() != nil {
		t.Fatal("the scheduler keeps the bias list of the start catalog")
	}
	runtime.KeepAlive(s)
}
