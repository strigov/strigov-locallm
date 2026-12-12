//go:build windows

package supervisor

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/fakeupstream"
	"github.com/strigov/strigov-locallm/internal/testutil"
)

func TestMain(m *testing.M) {
	switch os.Getenv("LOCALLM_TEST_HELPER") {
	case "jobhost":
		os.Exit(jobHost())
	case "jobflags":
		os.Exit(jobFlagsHelper())
	}
	os.Exit(testutil.Main(m))
}

// jobHost — процесс-«хост» для теста Job Object и S1: входит в job, запускает дочерний процесс
// через Supervisor.Start, печатает "CHILD <pid>" и ждёт, пока его убьют.
func jobHost() int {
	if err := EnterJob(); err != nil {
		fmt.Println("ERR", err)
		return 3
	}
	port, _ := strconv.Atoi(os.Getenv("LOCALLM_TEST_PORT"))
	var args []string
	if a := os.Getenv("LOCALLM_TEST_ARGS"); a != "" {
		args = strings.Split(a, "|")
	}
	exe := os.Getenv("LOCALLM_TEST_EXE")
	cfg := &config.Config{Llama: config.Llama{ServerExe: exe, Port: port,
		LoadTimeout: 300 * time.Second, StopTimeout: 10 * time.Second, LogLines: 100}}
	s := New(cfg, nil)
	up, err := s.Start(context.Background(), config.Model{ID: "child", Path: os.Getenv("LOCALLM_TEST_MODEL"), Args: args,
		RT: config.LlamaRuntimeSpec(exe, nil)})
	if err != nil {
		fmt.Println("ERR", err)
		return 4
	}
	// Потомки процесса запуска (режим spawn-first fakeupstream) — из списка процессов job запуска.
	line := fmt.Sprintf("CHILD %d", up.PID)
	if os.Getenv("LOCALLM_TEST_WAIT_DESCENDANT") != "" {
		deadline := time.Now().Add(10 * time.Second)
		for {
			s.mu.Lock()
			pids, _ := jobProcessIDs(s.cur.job)
			s.mu.Unlock()
			var others []string
			for _, pid := range pids {
				if pid != up.PID {
					others = append(others, strconv.Itoa(pid))
				}
			}
			// Режим spawn-first: ждать в job именно потомка из маркера (в job бывает и conhost.exe).
			want := true
			if marker := os.Getenv(fakeupstream.SpawnFirstEnv); marker != "" {
				data, _ := os.ReadFile(marker)
				want = slices.Contains(others, strings.TrimSpace(string(data)))
			}
			if (len(others) > 0 && want) || time.Now().After(deadline) {
				line += " " + strings.Join(others, " ")
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	fmt.Println(strings.TrimSpace(line))
	select {}
}

// jobFlagsHelper — процесс для TestEnterJobFlags: входит в job хоста и печатает "FLAGS <LimitFlags>".
func jobFlagsHelper() int {
	if err := EnterJob(); err != nil {
		fmt.Println("ERR", err)
		return 3
	}
	flags, err := jobLimitFlags()
	if err != nil {
		fmt.Println("ERR", err)
		return 4
	}
	fmt.Printf("FLAGS %#x\n", flags)
	return 0
}
