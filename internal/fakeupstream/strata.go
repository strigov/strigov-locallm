package fakeupstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// SpawnFirstEnv — переменная окружения режима spawn-first (J6): содержит путь файла-маркера; main проверяет её
// первой инструкцией, пишет маркер и запускает дочерний процесс ожидания.
const SpawnFirstEnv = "LOCALLM_FAKE_SPAWN_FIRST"

// ChildWaitFlag — внутренний флаг дочернего процесса ожидания (J6 и поддельный движок Strata).
const ChildWaitFlag = "--fake-child-wait"

// StrataPresetFile — имя файла пресета в папке теста (J8).
const StrataPresetFile = "preset.json"

// SpawnFirst пишет маркер и сразу запускает дочерний процесс (J6); после запуска маркер содержит PID потомка
// десятичным числом и переводом строки.
func SpawnFirst(markerPath string) error {
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(markerPath, []byte("started\n"), 0o644); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, ChildWaitFlag)
	cmd.Env = filterEnvVars(os.Environ(), SpawnFirstEnv, RecordEnv)
	if err := cmd.Start(); err != nil {
		return err
	}
	return os.WriteFile(markerPath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644)
}

// WaitForever блокирует дочерний процесс до завершения извне без паники deadlock.
func WaitForever() {
	for {
		time.Sleep(time.Hour)
	}
}

func filterEnvVars(env []string, drop ...string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		skip := false
		for _, d := range drop {
			if strings.EqualFold(name, d) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	return out
}

// StrataOptions — разобранные флаги режима strata.
type StrataOptions struct {
	ConfigPath string
	Parallel   int
	RawArgs    []string
	ChildExe   string              // если пусто — os.Executable()
	OnChild    func(p *os.Process) // тестовый хук: вызывается после запуска дочернего процесса (до его Wait)
}

type fakeSection struct {
	Loading       string `json:"loading"`
	CrashAfter    string `json:"crash_after"` // сервер выходит с кодом 3 через это время после старта, «движок» остаётся (J4)
	HealthNonJSON int64  `json:"health_non_json"`
	HealthBody    string `json:"health_body"`
}

// StrataServer — http.Handler поддельного сервера Strata (§15.2).
type StrataServer struct {
	o          StrataOptions
	rawConfig  map[string]any
	modelName  string
	aliases    []string
	maxContext int
	engineArgs []string

	loadingDur    time.Duration
	crashAfter    time.Duration
	healthNonJSON atomic.Int64
	healthBody    string

	start  time.Time
	mu     sync.Mutex
	loaded bool

	logMu sync.Mutex
	log   io.Writer

	recMu   sync.Mutex
	recPath string
	reqSeq  atomic.Int64
}

// NewStrataServer читает производный конфиг, проверяет конфликт --parallel с --batch/--slots (§3.1) и применяет пресет
// из тестовой папки, если STRATA_NO_PRESET не задана (J8).
func NewStrataServer(o StrataOptions, log io.Writer) (*StrataServer, error) {
	if o.Parallel <= 0 {
		o.Parallel = 1
	}
	if log == nil {
		log = io.Discard
	}
	data, err := os.ReadFile(o.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("read strata config: %w", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse strata config: %w", err)
	}
	var cfg struct {
		Args      []string    `json:"args"`
		ModelName string      `json:"model_name"`
		Aliases   []string    `json:"aliases"`
		Fake      fakeSection `json:"fake"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse strata config fields: %w", err)
	}
	splitArgs := kinds.SplitJoined(cfg.Args)
	if hasBatchOrSlots(splitArgs) {
		return nil, errors.New("--parallel conflicts with an explicit --batch/--slots in the saved engine args")
	}

	engineArgs := slices.Clone(splitArgs)
	if os.Getenv("STRATA_NO_PRESET") == "" {
		if preset := loadPresetArgs(); len(preset) > 0 {
			engineArgs = kinds.Merge(engineArgs, preset)
		}
	}

	s := &StrataServer{
		o:          o,
		rawConfig:  raw,
		modelName:  cfg.ModelName,
		aliases:    slices.Clone(cfg.Aliases),
		maxContext: parseMaxContext(engineArgs),
		engineArgs: engineArgs,
		healthBody: cfg.Fake.HealthBody,
		start:      time.Now(),
		loaded:     true,
		log:        log,
	}
	if cfg.Fake.Loading != "" {
		d, err := time.ParseDuration(cfg.Fake.Loading)
		if err != nil {
			return nil, fmt.Errorf("fake.loading: %w", err)
		}
		s.loadingDur = d
	}
	if cfg.Fake.CrashAfter != "" {
		d, err := time.ParseDuration(cfg.Fake.CrashAfter)
		if err != nil {
			return nil, fmt.Errorf("fake.crash_after: %w", err)
		}
		s.crashAfter = d
	}
	if cfg.Fake.HealthNonJSON > 0 {
		s.healthNonJSON.Store(cfg.Fake.HealthNonJSON)
		if s.healthBody == "" {
			s.healthBody = "loading..."
		}
	}
	return s, nil
}

func hasBatchOrSlots(args []string) bool {
	for _, a := range args {
		if a == "--batch" || a == "--slots" {
			return true
		}
	}
	return false
}

func parseMaxContext(args []string) int {
	val := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--max-context" {
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				val = n
			}
		}
	}
	return val
}

func loadPresetArgs() []string {
	dir := os.Getenv("STRATA_DATA_DIR")
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, StrataPresetFile))
	if err != nil {
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err == nil {
		return list
	}
	return nil
}

func (s *StrataServer) setRecordPath(path string) {
	s.recMu.Lock()
	s.recPath = path
	s.recMu.Unlock()
}

func (s *StrataServer) writeRecord(v any) {
	s.recMu.Lock()
	path := s.recPath
	s.recMu.Unlock()
	if path == "" {
		return
	}
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// recordStart пишет запись запуска: PID сервера и дочернего «движка» (сквозные тесты дерева процессов, §15.2).
func (s *StrataServer) recordStart(args []string, enginePID int) {
	exe, _ := os.Executable()
	if args == nil {
		args = []string{}
	}
	s.writeRecord(map[string]any{
		"type":        "start",
		"pid":         os.Getpid(),
		"engine_pid":  enginePID,
		"exe":         exe,
		"args":        args,
		"env":         os.Environ(),
		"config":      s.rawConfig,
		"engine_args": s.engineArgs,
	})
}

func (s *StrataServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	begin := time.Now()
	bodyBytes, _ := io.ReadAll(r.Body)
	seq := s.reqSeq.Add(1)
	s.writeRecord(map[string]any{
		"type":   "request",
		"seq":    seq,
		"method": r.Method,
		"path":   r.URL.Path,
		"query":  r.URL.RawQuery,
		"body":   string(bodyBytes),
	})

	rec := &recorder{ResponseWriter: w, status: http.StatusOK}
	s.route(rec, r, bodyBytes)
	s.logMu.Lock()
	fmt.Fprintf(s.log, "%s %s %s %d %dms aborted=%t\n", begin.UTC().Format(time.RFC3339Nano), r.Method, r.URL.Path,
		rec.status, time.Since(begin).Milliseconds(), r.Context().Err() != nil)
	s.logMu.Unlock()
}

func (s *StrataServer) isLoaded() bool {
	if time.Since(s.start) < s.loadingDur {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loaded
}

func (s *StrataServer) setLoaded(v bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded = v
	return s.loaded
}

func (s *StrataServer) isKnownModel(name string) bool {
	if name == "" {
		return false
	}
	if name == s.modelName {
		return true
	}
	return slices.Contains(s.aliases, name)
}

func (s *StrataServer) defaultModel() string {
	if len(s.aliases) > 0 && s.aliases[0] != "" {
		return s.aliases[0]
	}
	if s.modelName != "" {
		return s.modelName
	}
	return "strata"
}

func (s *StrataServer) responseModel(reqModel string) string {
	if s.isKnownModel(reqModel) {
		return reqModel
	}
	return s.defaultModel()
}

// looksLikeStrataCatalogID повторяет проверку имён Service.check_model сервера Strata (§3.1).
func looksLikeStrataCatalogID(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, prefix := range []string{"qwen3.8-flash-next", "qwen3.6-", "hy4-flash"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	for _, size := range []string{"iq3_s", "ud-q4_k_xl", "sq-15"} {
		if strings.Contains(low, size) {
			return true
		}
	}
	return false
}

func (s *StrataServer) route(w http.ResponseWriter, r *http.Request, body []byte) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/health":
		s.handleHealth(w)
	case r.Method == http.MethodGet && r.URL.Path == "/props":
		s.handleProps(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/load":
		writeJSON(w, http.StatusOK, map[string]any{"loaded": s.setLoaded(true)})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/unload":
		writeJSON(w, http.StatusOK, map[string]any{"loaded": s.setLoaded(false)})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/vram":
		s.handleVRAM(w, body)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/completions"):
		s.handleOpenAIGen(w, r, body)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		s.handleAnthropicMessages(w, body)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/count_tokens":
		writeJSON(w, http.StatusOK, map[string]any{"input_tokens": 10})
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/responses" || strings.HasPrefix(r.URL.Path, "/v1/responses/")):
		s.handleResponses(w, body)
	default:
		writeJSON(w, http.StatusNotFound, errorBody(http.StatusNotFound, "not found: "+r.Method+" "+r.URL.Path))
	}
}

func (s *StrataServer) handleHealth(w http.ResponseWriter) {
	for {
		cur := s.healthNonJSON.Load()
		if cur <= 0 {
			break
		}
		if s.healthNonJSON.CompareAndSwap(cur, cur-1) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, s.healthBody)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"loaded":      s.isLoaded(),
		"model_name":  s.modelName,
		"max_context": s.maxContext,
	})
}

func (s *StrataServer) handleProps(w http.ResponseWriter, r *http.Request) {
	if qm := r.URL.Query().Get("model"); qm != "" && !s.isKnownModel(qm) {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"message": "model not found",
				"type":    "not_found_error",
				"code":    http.StatusNotFound,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total_slots": s.o.Parallel,
		"model_alias": s.defaultModel(),
	})
}

func (s *StrataServer) handleVRAM(w http.ResponseWriter, body []byte) {
	var req struct {
		Loaded *bool `json:"loaded"`
	}
	_ = json.Unmarshal(body, &req)
	s.mu.Lock()
	if req.Loaded != nil {
		s.loaded = *req.Loaded
	} else {
		s.loaded = !s.loaded
	}
	cur := s.loaded
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"loaded": cur})
}

func (s *StrataServer) checkGenModel(w http.ResponseWriter, body []byte) (reqModel string, stream bool, ok bool) {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Model != "" && !s.isKnownModel(req.Model) && looksLikeStrataCatalogID(req.Model) {
		// R8 / S11: реальный сервер Strata отвечает 404 model_not_found.
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"message": "model_not_found: " + req.Model,
				"type":    "not_found_error",
				"code":    "model_not_found",
			},
		})
		return "", false, false
	}
	return req.Model, req.Stream, true
}

func (s *StrataServer) handleOpenAIGen(w http.ResponseWriter, r *http.Request, body []byte) {
	reqModel, stream, ok := s.checkGenModel(w, body)
	if !ok {
		return
	}
	model := s.responseModel(reqModel)
	chat := r.URL.Path == "/v1/chat/completions"
	if !stream {
		usage := map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}
		if chat {
			writeJSON(w, http.StatusOK, map[string]any{
				"id": "strata-1", "object": "chat.completion", "created": time.Now().Unix(), "model": model,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
				"usage":   usage,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "strata-1", "object": "text_completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "text": "ok", "finish_reason": "stop"}},
			"usage":   usage,
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flush(w)
	var chunk map[string]any
	if chat {
		chunk = map[string]any{
			"id": "strata-1", "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "ok"}, "finish_reason": nil}},
		}
	} else {
		chunk = map[string]any{
			"id": "strata-1", "object": "text_completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "text": "ok", "finish_reason": nil}},
		}
	}
	b, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	flush(w)
}

func (s *StrataServer) handleAnthropicMessages(w http.ResponseWriter, body []byte) {
	reqModel, _, ok := s.checkGenModel(w, body)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      "msg_strata_1",
		"type":    "message",
		"role":    "assistant",
		"model":   s.responseModel(reqModel),
		"content": []any{map[string]any{"type": "text", "text": "ok"}},
		"usage":   map[string]any{"input_tokens": 1, "output_tokens": 1},
	})
}

func (s *StrataServer) handleResponses(w http.ResponseWriter, body []byte) {
	reqModel, _, ok := s.checkGenModel(w, body)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":     "resp_strata_1",
		"object": "response",
		"model":  s.responseModel(reqModel),
		"status": "completed",
		"output": []any{map[string]any{
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": "ok"}},
		}},
	})
}

// runStrata запускает поддельный сервер Strata и дочерний «движок» в режиме ожидания (§15.2).
func runStrata(ctx context.Context, c Config, stdout, stderr io.Writer, exit func(int)) error {
	s, err := NewStrataServer(c.Strata, stdout)
	if err != nil {
		return err
	}

	exe := c.Strata.ChildExe
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("executable path: %w", err)
		}
	}
	childArgs := append([]string{ChildWaitFlag}, s.engineArgs...)
	child := exec.Command(exe, childArgs...)
	child.Env = filterEnvVars(os.Environ(), RecordEnv, SpawnFirstEnv)
	if err := child.Start(); err != nil {
		return fmt.Errorf("spawn engine child: %w", err)
	}
	if c.Strata.OnChild != nil {
		c.Strata.OnChild(child.Process)
	}
	if rec := os.Getenv(RecordEnv); rec != "" {
		s.setRecordPath(rec)
		s.recordStart(c.Strata.RawArgs, child.Process.Pid)
	}
	if s.crashAfter > 0 && exit != nil {
		t := time.AfterFunc(s.crashAfter, func() {
			fmt.Fprintln(stderr, "fakeupstream(strata): simulated crash")
			exit(3)
		})
		defer t.Stop()
	}
	childDone := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(childDone)
	}()

	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		_ = child.Process.Kill()
		<-childDone
		return err
	}

	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
		_ = child.Process.Kill()
	}()
	fmt.Fprintf(stderr, "fakeupstream(strata): listening on %s parallel=%d\n", ln.Addr(), c.Strata.Parallel)
	err = srv.Serve(ln)
	_ = child.Process.Kill()
	<-childDone
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
