package scheduler_test

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
)

// F12 (Q17): каталог бэкенду передаётся явно — в New и после принятого Reconfigure; отклонённый Reconfigure (RC0)
// каталог бэкенда не меняет.
func TestF12BackendSeesCatalog(t *testing.T) {
	b := schedtest.New()
	s, _ := schedtest.Start(t, schedtest.Config("a", "b"), b)
	if got := b.Catalogs(); !reflect.DeepEqual(got, [][]string{{"a", "b"}}) {
		t.Fatalf("after New: %v", got)
	}
	l, err := s.Acquire(ctxFor(t, 5*time.Second), "a", false)
	if err != nil {
		t.Fatal(err)
	}
	var iu *scheduler.InUseError
	if err := s.Reconfigure(schedtest.Config("b").Models, true); !errors.As(err, &iu) {
		t.Fatalf("guard: %v", err)
	}
	if got := b.Catalogs(); !reflect.DeepEqual(got, [][]string{{"a", "b"}}) {
		t.Fatalf("after refused Reconfigure: %v", got)
	}
	l.Release()
	if err := s.Reconfigure(schedtest.Config("a", "c").Models, true); err != nil {
		t.Fatal(err)
	}
	if got := b.Catalogs(); !reflect.DeepEqual(got, [][]string{{"a", "b"}, {"a", "c"}}) {
		t.Fatalf("after Reconfigure: %v", got)
	}
}

// orderBackend — SetCatalog запоминает каталог опубликованного снимка в момент вызова (П3).
type orderBackend struct {
	*schedtest.Backend
	s    atomic.Pointer[scheduler.Scheduler]
	mu   sync.Mutex
	seen [][]string
}

func (b *orderBackend) SetCatalog(c []config.Model) {
	b.Backend.SetCatalog(c)
	s := b.s.Load()
	if s == nil {
		return
	}
	var ids []string
	for _, m := range s.Snapshot().Catalog {
		ids = append(ids, m.ID)
	}
	b.mu.Lock()
	b.seen = append(b.seen, ids)
	b.mu.Unlock()
}

// F12 П3 (Q20, Q21): каталог бэкенду передаётся в цикле владельца при принятом Reconfigure ДО публикации снимка и
// до эффектов шага (любого StartModel): в момент SetCatalog опубликован ещё прежний каталог.
func TestF12SetCatalogBeforePublish(t *testing.T) {
	b := &orderBackend{Backend: schedtest.New()}
	s, _ := schedtest.Start(t, schedtest.Config("a", "b"), b, func(s *scheduler.Scheduler) { b.s.Store(s) })
	if err := s.Reconfigure(schedtest.Config("a", "c").Models, true); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	seen := slices.Clone(b.seen)
	b.mu.Unlock()
	if !reflect.DeepEqual(seen, [][]string{{"a", "b"}}) {
		t.Fatalf("snapshot catalog at SetCatalog: %v, want [[a b]] (before publication)", seen)
	}
	if got := b.Catalogs(); !reflect.DeepEqual(got, [][]string{{"a", "b"}, {"a", "c"}}) {
		t.Fatalf("catalogs %v", got)
	}
}
