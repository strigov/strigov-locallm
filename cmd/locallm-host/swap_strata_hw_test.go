//go:build hw && windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gateway"
	"github.com/strigov/strigov-locallm/internal/hwtest"
	"github.com/strigov/strigov-locallm/internal/scheduler"
	"github.com/strigov/strigov-locallm/internal/scheduler/schedtest"
	"github.com/strigov/strigov-locallm/internal/supervisor"
	"github.com/strigov/strigov-locallm/internal/testutil"
	"github.com/strigov/strigov-locallm/internal/vram"
)

func absDiff(a, b int64) int64 {
	if a >= b {
		return a - b
	}
	return b - a
}

// TestSwapStrataHW — §15.3 (AC28): 1 начальная загрузка и 6 пересадок по кругу
// «модель llama → модель первого рантайма Strata → модель второго» через POST /api/swap;
// после каждой выгрузки VRAM возвращается к исходному уровню в пределах vram_margin_mib,
// процессов llama-server.exe, strata.exe, strata-vision.exe и серверов Strata не остаётся.
func TestSwapStrataHW(t *testing.T) {
	exe := hwtest.LlamaExe(t)
	llamaModel := hwtest.SmallModel(t)
	strataDirs := hwtest.StrataRuntimes(t)
	strataModels := hwtest.StrataModels(t)
	if len(strataDirs) < 2 || len(strataModels) < 2 {
		t.Skip("LOCALLM_STRATA_RUNTIMES and LOCALLM_STRATA_MODELS must each have at least 2 entries")
	}
	hwtest.NoOrphans(t)
	if err := supervisor.EnterJob(); err != nil {
		t.Fatalf("EnterJob: %v", err)
	}

	dir1, err := config.Canonical(strataDirs[0])
	if err != nil {
		t.Fatalf("canonical %s: %v", strataDirs[0], err)
	}
	dir2, err := config.Canonical(strataDirs[1])
	if err != nil {
		t.Fatalf("canonical %s: %v", strataDirs[1], err)
	}

	tmp := t.TempDir()
	logDir := filepath.Join(tmp, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := hwtest.Config(t, exe, testutil.FreePort(t),
		config.Model{
			ID:   "llama1",
			Path: llamaModel,
			RT:   config.LlamaRuntimeSpec(exe, hwtest.DefaultArgs),
		},
		config.Model{
			ID:   "strata1",
			Path: strataModels[0],
			RT: config.RuntimeSpec{
				ID:        "strata1",
				Kind:      config.KindStrata,
				Dir:       dir1,
				Available: true,
			},
		},
		config.Model{
			ID:   "strata2",
			Path: strataModels[1],
			RT: config.RuntimeSpec{
				ID:        "strata2",
				Kind:      config.KindStrata,
				Dir:       dir2,
				Available: true,
			},
		},
	)
	cfg.Path = filepath.Join(tmp, "locallm.yaml")
	cfg.Logging = config.Logging{Dir: logDir, Level: "debug", MaxSizeMiB: 10, MaxFiles: 5}
	cfg.Swap.WaitTimeout = exampleWaitTimeout(t)

	var logBuf lockedBuffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe, err := vram.Detect(ctx, cfg.Vram.Source, log)
	if err != nil {
		t.Fatal(err)
	}
	baselineMiB, err := probe.UsageMiB(ctx)
	if err != nil {
		t.Fatalf("initial UsageMiB: %v", err)
	}
	sup := supervisor.New(cfg, log)
	fatal := make(chan error, 1)
	sched := scheduler.New(cfg, sup, probe, scheduler.Init{}, func(err error) { fatal <- err }, log)
	go sched.Run(ctx)
	srv := httptest.NewServer(gateway.New(config.NewLive(cfg), sched, sup, probe, [][]byte{[]byte(hwKey)}, log))
	t.Cleanup(func() {
		srv.Close()
		_ = sup.Stop(context.Background())
		if t.Failed() {
			t.Logf("host log tail:\n%s", lastLines(logBuf.String(), 200))
		}
	})
	t.Logf("vram source %s, baseline %d MiB, margin %d MiB, wait_timeout %s, strata1=%s (%s), strata2=%s (%s)",
		probe.Name(), baselineMiB, cfg.Swap.VRAMMarginMiB, cfg.Swap.WaitTimeout, strataModels[0], dir1, strataModels[1], dir2)

	// 1 начальная загрузка + 6 пересадок по кругу: llama1 -> strata1 -> strata2 -> llama1 -> strata1 -> strata2 -> llama1.
	order := []string{"llama1", "strata1", "strata2", "llama1", "strata1", "strata2", "llama1"}
	var longest time.Duration
	for i, model := range order {
		trCtx, trStop := context.WithCancel(ctx)
		trace := tracePhases(trCtx, sched)
		start := time.Now()
		resp, body := hwPost(t, srv.URL+"/api/swap", `{"model":"`+model+`"}`)
		took := time.Since(start)
		trStop()
		steps := <-trace
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("swap %d -> %s: %d %s\nhost log tail:\n%s", i, model, resp.StatusCode, body, lastLines(logBuf.String(), 60))
		}
		var got struct {
			Model    string `json:"model"`
			State    string `json:"state"`
			WaitedMs int64  `json:"waited_ms"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Model != model || got.State != "ready" {
			t.Fatalf("swap %d -> %s: %v %s", i, model, err, body)
		}
		sn := sched.Snapshot()
		if sn.Phase != scheduler.PhaseReady || sn.Current != model {
			t.Fatalf("swap %d -> %s: phase %s, current %q", i, model, sn.Phase, sn.Current)
		}
		for id, f := range sn.Failed {
			if f.Active(time.Now()) {
				t.Fatalf("swap %d: model %s is marked failed: %s", i, id, f.Message)
			}
		}
		select {
		case err := <-fatal:
			t.Fatalf("swap %d: fatal: %v", i, err)
		default:
		}
		if i > 0 {
			if sn.LastVRAMWait == nil || sn.LastVRAMWait.Unknown {
				t.Errorf("swap %d -> %s: missing measured LastVRAMWait after unload", i, model)
			} else {
				if sn.LastVRAMWait.TimedOut {
					t.Errorf("swap %d -> %s: VRAM wait timed out (last %d MiB)", i, model, sn.LastVRAMWait.LastMiB)
				}
				if absDiff(sn.LastVRAMWait.LastMiB, baselineMiB) > cfg.Swap.VRAMMarginMiB {
					t.Errorf("swap %d -> %s: VRAM after unload = %d MiB, initial baseline = %d MiB (margin ±%d MiB)",
						i, model, sn.LastVRAMWait.LastMiB, baselineMiB, cfg.Swap.VRAMMarginMiB)
				}
			}
		}
		if took >= cfg.Swap.WaitTimeout {
			t.Errorf("swap %d -> %s took %s, not shorter than wait_timeout %s", i, model, took, cfg.Swap.WaitTimeout)
		}
		longest = max(longest, took)
		vw := "-"
		if lw := sn.LastVRAMWait; lw != nil {
			vw = fmt.Sprintf("%s (timed_out=%v, last %d MiB)", lw.Waited.Round(10*time.Millisecond), lw.TimedOut, lw.LastMiB)
		}
		t.Logf("swap %2d -> %s: %s (waited_ms=%d); phases: %s; vram wait: %s",
			i, model, took.Round(10*time.Millisecond), got.WaitedMs, formatPhases(steps, start.Add(took)), vw)
	}
	t.Logf("TestSwapStrataHW: %d/%d ready (1 initial load + 6 swaps); longest %s; wait_timeout %s",
		len(order), len(order), longest.Round(time.Second), cfg.Swap.WaitTimeout)
	for _, bad := range []string{"did not exit within stop_timeout", "exit not confirmed", "backend tree did not exit", "model failed"} {
		if strings.Contains(logBuf.String(), bad) {
			t.Errorf("host log contains %q", bad)
		}
	}

	resp, body := hwPost(t, srv.URL+"/api/unload", "")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("/api/unload: %d %s", resp.StatusCode, body)
	}
	schedtest.Eventually(t, 2*time.Minute, func() bool { return sched.Snapshot().Phase == scheduler.PhaseEmpty })
	hwtest.NoOrphans(t)
	sn := sched.Snapshot()
	if sn.LastVRAMWait == nil || sn.LastVRAMWait.Unknown {
		t.Errorf("final unload: missing measured LastVRAMWait")
	} else {
		if sn.LastVRAMWait.TimedOut {
			t.Errorf("final unload: VRAM wait timed out (last %d MiB)", sn.LastVRAMWait.LastMiB)
		}
		if absDiff(sn.LastVRAMWait.LastMiB, baselineMiB) > cfg.Swap.VRAMMarginMiB {
			t.Errorf("final unload LastVRAMWait = %d MiB, initial baseline = %d MiB (margin ±%d MiB)",
				sn.LastVRAMWait.LastMiB, baselineMiB, cfg.Swap.VRAMMarginMiB)
		}
	}
	afterMiB, err := probe.UsageMiB(ctx)
	if err != nil {
		t.Fatalf("final UsageMiB: %v", err)
	}
	if absDiff(afterMiB, baselineMiB) > cfg.Swap.VRAMMarginMiB {
		t.Errorf("VRAM after unload = %d MiB, initial baseline = %d MiB (margin ±%d MiB)", afterMiB, baselineMiB, cfg.Swap.VRAMMarginMiB)
	}
}
