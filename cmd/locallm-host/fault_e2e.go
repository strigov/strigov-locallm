//go:build e2efault

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gateway"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/supervisor"
)

// applyFaults — внедрение отказов и тестовые хуки для сквозных тестов. Файл собирается только с тегом e2efault;
// release-сборка (scripts\build.ps1) содержит fault_none.go.
//
// Всегда в этой сборке: значка в трее нет (tray = nil), браузер не запускается — адрес дописывается строкой в файл
// LOCALLM_E2E_OPENURL (без переменной — ошибка «browser is disabled in e2e builds»).
//
//	LOCALLM_E2E_QUIT=stdin — строка "quit" в stdin запускает штатный выход (§11.6) с reason=test.
//	LOCALLM_E2E_FAULT=job  — вход в Job Object «не удался» → код выхода 3;
//	LOCALLM_E2E_FAULT=stop — Stop бэкенда сообщает ErrStopUnconfirmed и процесс не останавливает → код выхода 7,
//	                          а живой llama-server (в тестах fakeupstream.exe) завершает Job Object при выходе хоста.
//	LOCALLM_E2E_FAULT=tree — опрос job запуска супервизора всегда сообщает один активный процесс (§7.2 v3, J7 (г)):
//	                          выход дерева не подтверждается, следующий Start — ErrStopUnconfirmed → код выхода 7.
//
// Любое другое значение (и пустое) ничего не меняет.
//
//	LOCALLM_E2E_AFTER_RECONFIGURE=<имя> — шов контроллера между шагами 8 и 9 PUT (H34 (б)): загрузка имени <имя>
//	                          (пока она не принята автоматом) и ожидание до 30 с, пока процесс не запущен и не готов
//	                          (Backend.Start завершён); запись файла и live.Store идут после этого.
func applyFaults(s *sys) {
	s.tray = nil
	s.openURL = func(_ *slog.Logger, url string) error {
		path := os.Getenv("LOCALLM_E2E_OPENURL")
		if path == "" {
			return errors.New("browser is disabled in e2e builds")
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, url)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
	if os.Getenv("LOCALLM_E2E_QUIT") == "stdin" {
		s.testQuit = func(quit func()) {
			go func() {
				sc := bufio.NewScanner(os.Stdin)
				for sc.Scan() {
					if strings.TrimSpace(sc.Text()) == "quit" {
						quit()
						return
					}
				}
			}()
		}
	}
	if name := os.Getenv("LOCALLM_E2E_AFTER_RECONFIGURE"); name != "" {
		s.afterReconfigure = func(sched *scheduler.Scheduler) func() {
			done := false // шов вызывается под modelsMu контроллера: вызовы последовательны
			return func() {
				if done || sched.Load(name) != nil {
					return // имени ещё нет в каталоге автомата
				}
				done = true
				for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
					// Current ставится до Backend.Start: ждать готовности, иначе старт мог бы пройти после live.Store
					if snap := sched.Snapshot(); snap.Current == name && snap.Phase == scheduler.PhaseReady {
						return
					}
				}
			}
		}
	}
	switch os.Getenv("LOCALLM_E2E_FAULT") {
	case "job":
		s.enterJob = func() error { return errors.New("e2e fault: job object unavailable") }
	case "stop":
		next := s.backend
		s.backend = func(cfg *config.Config, log *slog.Logger) (scheduler.Backend, gateway.LogSource) {
			b, logs := next(cfg, log)
			return stopNeverConfirms{b}, logs
		}
	case "tree":
		next := s.backend
		s.backend = func(cfg *config.Config, log *slog.Logger) (scheduler.Backend, gateway.LogSource) {
			b, logs := next(cfg, log)
			if sup, ok := b.(*supervisor.Supervisor); ok {
				sup.FaultTreeNeverEmpty()
			}
			return b, logs
		}
	}
}

// stopNeverConfirms — Backend, у которого остановка не подтверждается (§7.4): процесс остаётся жив.
type stopNeverConfirms struct{ scheduler.Backend }

func (stopNeverConfirms) Stop(context.Context) error { return scheduler.ErrStopUnconfirmed }
