package supervisor

import (
	"context"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime"
	"github.com/strigov/strigov-locallm/internal/scheduler"
)

// F12 (Q17): Supervisor — scheduler.Backend с явным SetCatalog; держит пути исходных файлов всех моделей каталога
// (run-конфиги Strata и BiasFiles, без .gguf) для Host.Sources в Prepare.
func TestF12SupervisorSetCatalog(t *testing.T) {
	var b scheduler.Backend = New(&config.Config{}, nil)
	s := b.(*Supervisor)
	if s.Sources() != nil {
		t.Fatalf("sources before SetCatalog: %v", s.Sources())
	}
	b.SetCatalog([]config.Model{
		{ID: "a", RT: config.RuntimeSpec{Kind: config.KindStrata}, Path: `C:\s\a.json`, BiasFiles: []string{`C:\l\ru.json`}},
		{ID: "a-p", RT: config.RuntimeSpec{Kind: config.KindStrata}, Path: `C:\s\a.json`, BiasFiles: []string{`C:\l\ru.json`}},
		{ID: "l", RT: config.RuntimeSpec{Kind: config.KindLlama}, Path: `\\nas\m\l.gguf`, BiasFiles: []string{`C:\l\en.json`}},
	})
	if got, want := s.Sources(), []string{`C:\s\a.json`, `C:\l\ru.json`, `C:\l\en.json`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources %v, want %v", got, want)
	}
	b.SetCatalog(nil)
	if got := s.Sources(); len(got) != 0 {
		t.Fatalf("sources after empty catalog: %v", got)
	}
}

// F12 П3 (Q20, Q21, R7): пересечение — загрузка B ждёт освобождения порта, в это время принят Reconfigure с новой
// моделью C; Prepare B получает исходники каталога, действующего в момент сверки (после ожидания порта), — с C.
func TestF12PrepareSeesCatalogAfterPortWait(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	cfg := &config.Config{}
	cfg.Llama.Port = port
	s := New(cfg, nil)
	got := make(chan []string, 1)
	prev := prepareLaunch
	prepareLaunch = func(m config.Model, h runtime.Host) (runtime.Launch, error) {
		got <- h.Sources
		return runtime.Launch{}, &runtime.Error{Reason: "prepare", Message: "stop here"}
	}
	t.Cleanup(func() { prepareLaunch = prev })
	strata := config.RuntimeSpec{ID: "s", Kind: config.KindStrata, Available: true}
	s.SetCatalog([]config.Model{{ID: "b", RT: strata, Path: `C:\s\b.json`}})
	done := make(chan error, 1)
	go func() {
		_, err := s.Start(context.Background(), config.Model{ID: "b", RT: strata, Path: `C:\s\b.json`})
		done <- err
	}()
	time.Sleep(400 * time.Millisecond) // Start ждёт порт
	s.SetCatalog([]config.Model{
		{ID: "b", RT: strata, Path: `C:\s\b.json`},
		{ID: "c", RT: strata, Path: `C:\s\c.json`, BiasFiles: []string{`C:\l\c.json`}},
	})
	ln.Close()
	select {
	case src := <-got:
		if want := []string{`C:\s\b.json`, `C:\s\c.json`, `C:\l\c.json`}; !reflect.DeepEqual(src, want) {
			t.Fatalf("Prepare sources %v, want %v", src, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Prepare not called")
	}
	if err := <-done; err == nil {
		t.Fatal("Start succeeded")
	}
}
