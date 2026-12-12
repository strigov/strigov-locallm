package kinds_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// strataInstalls — папки установок Strata для сверки: LOCALLM_STRATA_RUNTIMES (через ";", как в §15.3), без неё —
// C:\Strata-Q4 и C:\Strata-QFN, если они есть.
func strataInstalls(t *testing.T) []string {
	t.Helper()
	var dirs []string
	if v := os.Getenv("LOCALLM_STRATA_RUNTIMES"); v != "" {
		for _, d := range strings.Split(v, ";") {
			if d = strings.TrimSpace(d); d != "" {
				dirs = append(dirs, d)
			}
		}
	} else {
		for _, d := range []string{`C:\Strata-Q4`, `C:\Strata-QFN`} {
			if _, err := os.Stat(filepath.Join(d, "terminal", "current", "python", "python.exe")); err == nil {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) == 0 {
		t.Skip("no Strata install (LOCALLM_STRATA_RUNTIMES, C:\\Strata-Q4, C:\\Strata-QFN)")
	}
	return dirs
}

// installVersion — первая строка terminal\current\VERSION установки.
func installVersion(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "terminal", "current", "VERSION"))
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(line)
}

type refRequest struct {
	Split [][]string `json:"split,omitempty"`
	Merge []obj      `json:"merge,omitempty"`
	Cards []obj      `json:"cards,omitempty"`
	Extra []obj      `json:"extra,omitempty"`
	MTP   [][]string `json:"mtp_ready,omitempty"`
}

type refReply struct {
	Split [][]string                          `json:"split"`
	Merge [][]string                          `json:"merge"`
	Cards []struct{ Engine, Encoder *string } `json:"cards"`
	Extra [][]string                          `json:"extra"`
	MTP   []*bool                             `json:"mtp_ready"`
}

// callInstall запускает testdata/strata_ref.py питоном установки (python -I -B, только чтение установки, срок 30 с).
func callInstall(t *testing.T, dir string, req refRequest) refReply {
	t.Helper()
	helper, err := filepath.Abs("testdata/strata_ref.py")
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(dir, "terminal", "current")
	in, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(current, "python", "python.exe"), "-I", "-B", helper, current)
	cmd.Dir = t.TempDir()
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "STRATA_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("strata_ref.py: %v\n%s", err, stderr.String())
	}
	var last []byte
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
			last = append([]byte{}, line...)
		}
	}
	var reply refReply
	if err := json.Unmarshal(last, &reply); err != nil {
		t.Fatalf("strata_ref.py reply: %v\n%s", err, out)
	}
	return reply
}

var splitCases = [][]string{
	{"--pack", "p", "--batch 4", "--slots=2", "--parallel 2"},
	{"--a", "--b=1", "--c 2"},
	{"--prefill 2048", "--kv", "int8"},
	{"--x  y z", "--=1", "-b 2", "--c= 3", "--d ", "--e=", "value"},
	{"value first", "--a=1"},
	{"--batch 4", "--slots 2", "--x  y ", "--kv　int8", "--y1", "--z​1"},
}

func strPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// U4 §15.2: split_joined_args, capture и merge установки против kinds; черновик Qwen4 — extra_args установки.
func TestU4MatchesInstall(t *testing.T) {
	for _, dir := range strataInstalls(t) {
		t.Run("terminal-"+installVersion(t, dir), func(t *testing.T) {
			f := newQwen4Files(t)
			req := refRequest{Split: splitCases}
			for _, c := range manualCases {
				m := obj{"args": c.args}
				if c.user != nil {
					m["user_args"] = c.user
				}
				if c.written != nil {
					m["args_written"] = c.written
				}
				req.Merge = append(req.Merge, m)
			}
			var passing []draftCase
			for _, c := range draftCases(f) {
				if !c.install {
					continue
				}
				r, err := kinds.Derive(readRC(t, qwen4RC(f, qwen4Args, c.change)), input([]string{"--max-context", "262144"}, c.profile))
				if err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				var cfg obj
				if err := json.Unmarshal(r.Config, &cfg); err != nil {
					t.Fatal(err)
				}
				req.Extra = append(req.Extra, cfg)
				passing = append(passing, c)
			}
			// слой MTP при drafting mtp (mtp_ready установки по итоговому списку)
			base := t.TempDir()
			have := filepath.Join(base, "have", "rt")
			stub(t, filepath.Join(have, "experts.bin"), "x")
			mac := filepath.Join(base, "mac", "rt")
			stub(t, filepath.Join(mac, "keep"), "")
			stub(t, filepath.Join(base, "mac", "mtp-q2_0.gguf"), "x")
			mtpArgs := [][]string{{"--pack", "p", "--mtp", have}, {"--pack", "p", "--mtp", mac}, {"--pack", "p"},
				{"--pack", "p", "--mtp", "4"}, {"--pack", "p", "--mtp", filepath.Join(base, "gone")}, {"--pack", "p", "--mtp", `mtpt`}}
			var mtpFinal [][]string
			var mtpErr []error
			for _, a := range mtpArgs {
				r, err := kinds.Derive(readRC(t, rcWith(a, obj{"drafting": "mtp"})), input(nil, []string{"--spec-min-p", "0.6"}))
				mtpFinal = append(mtpFinal, append(append([]string{}, a...), "--spec-min-p", "0.6"))
				if err == nil {
					mtpFinal[len(mtpFinal)-1] = r.Args
				}
				mtpErr = append(mtpErr, err)
			}
			req.MTP = mtpFinal
			reply := callInstall(t, dir, req)
			for i := range mtpArgs {
				ready := reply.MTP[i] == nil || *reply.MTP[i]
				if ready != (mtpErr[i] == nil) {
					t.Fatalf("mtp args %q: install mtp_ready %v, kinds %v", mtpArgs[i], reply.MTP[i], mtpErr[i])
				}
			}
			for i, a := range splitCases {
				eqArgs(t, "split "+strings.Join(a, "|"), kinds.SplitJoined(a), reply.Split[i])
			}
			for i, c := range manualCases {
				got, _ := kinds.Base(readRC(t, c.cfg()))
				install := reply.Merge[i]
				if c.wantInstall != nil {
					// U4 (е): намеренное отличие п. 4 §6.4 — установка оставляет две группы, kinds — одну
					eqArgs(t, "install "+c.name, install, c.wantInstall)
					eqArgs(t, "kinds "+c.name, got, c.wantBase)
					continue
				}
				eqArgs(t, "case "+c.name+" (kinds vs install)", got, install)
			}
			for i, c := range passing {
				engine := reply.Extra[i]
				for j := 0; j+1 < len(c.profile); j += 2 {
					flag, value := c.profile[j], c.profile[j+1]
					at := slices.Index(engine, flag)
					if at < 0 || at+1 >= len(engine) || engine[at+1] != value || slices.Contains(engine[at+1:], flag) {
						t.Fatalf("%s: engine args %q lack one group %s %s", c.name, engine, flag, value)
					}
				}
				if c.name == "layer on --spec 4" {
					at := slices.Index(engine, "--spec-min-p")
					if at < 0 || engine[at+1] != "0.5" || !slices.Contains(engine, "--mtp") {
						t.Fatalf("%s: engine args %q", c.name, engine)
					}
				}
			}
		})
	}
}

// U9 §15.2: номера карт движка и кодировщика — hip_visible, ветви child_env и vision_env установки.
func TestU9MatchesInstall(t *testing.T) {
	for _, dir := range strataInstalls(t) {
		t.Run("terminal-"+installVersion(t, dir), func(t *testing.T) {
			req := refRequest{}
			for _, c := range cardCases {
				req.Cards = append(req.Cards, rcWith([]string{"--pack", "p"}, c.cfg))
			}
			reply := callInstall(t, dir, req)
			for i, c := range cardCases {
				got := reply.Cards[i]
				if strPtr(got.Engine) != c.engine || strPtr(got.Encoder) != c.encoder {
					t.Fatalf("%s: install engine %q encoder %q, want %q %q", c.name, strPtr(got.Engine), strPtr(got.Encoder), c.engine, c.encoder)
				}
				// отказ kinds совпадает с тем, что процессы получили бы разные карты
				vision, _ := c.cfg["vision"].(obj)
				onGPU := vision != nil && vision["gpu"] != false && vision["gpu"] != nil
				_, ownEnv := vision["env"]
				differ := !reflect.DeepEqual(got.Engine, got.Encoder) && (got.Encoder != nil)
				wantRefuse := onGPU && (ownEnv || differ)
				_, err := kinds.Derive(readRC(t, rcWith([]string{"--pack", "p"}, c.cfg)), input(nil, nil))
				if (err != nil) != wantRefuse {
					t.Fatalf("%s: kinds refusal %v, install cards engine %q encoder %q", c.name, err, strPtr(got.Engine), strPtr(got.Encoder))
				}
			}
		})
	}
}
