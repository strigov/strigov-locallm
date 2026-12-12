// Package supervisor владеет процессом рантайма (§7 v3): группа процессов запуска, запуск по m.RT, /health, остановка
// и подтверждение дерева, вывод.
package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime"
	"github.com/strigov/strigov-locallm/internal/scheduler"
)

var _ scheduler.Backend = (*Supervisor)(nil)

// treePoll — период опроса группы процессов при подтверждении выхода дерева (§7.2 v3).
const treePoll = 50 * time.Millisecond

type proc struct {
	cmd   *exec.Cmd
	model string
	rt    string // m.RT.ID
	kind  string // m.RT.Kind
	pid   int
	since time.Time
	gen   uint64
	processTree
	exited chan struct{} // закрывается после выхода процесса; info валидно после этого
	info   scheduler.ExitInfo
	done   chan scheduler.ExitInfo // буфер 1: одно значение, затем close (Upstream.Done)

	cleaned  chan struct{} // закрывается после дочистки дерева после выхода процесса; cleanErr валидно после этого
	cleanErr error

	treeMu   sync.Mutex // одна остановка дерева за раз
	treeDone bool       // выход дерева подтверждён
}

type Supervisor struct {
	log *slog.Logger

	// Ключи locallm.yaml, которые меняются только перезапуском (§4.4 v3); всё о рантайме — из m.RT.
	host        runtime.Host
	stopTimeout time.Duration
	logLines    int

	sources atomic.Pointer[[]string] // исходные файлы моделей действующего каталога (SetCatalog, Q17)

	mu   sync.Mutex
	cur  *proc
	bufs map[string]*ringBuffer
	last string
	gen  uint64 // счётчик запусков супервизора (для строки-разделителя)

	treeHooks
	pollInterval time.Duration // 250 мс (§7.3)
	portWait     time.Duration // 5 с (§7.2 п. 1)
	health       *http.Client
}

// New сохраняет из cfg только ключи перезапуска: runtime.HostFrom (порт, каталоги run и журналов), stop_timeout и
// log_lines. Программу, папку, аргументы и вид запуска супервизор берёт из m.RT при Start (§4.4 v3).
func New(cfg *config.Config, log *slog.Logger) *Supervisor {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	var stopTimeout time.Duration
	var logLines int
	if cfg != nil {
		stopTimeout, logLines = cfg.Llama.StopTimeout, cfg.Llama.LogLines
	}
	return &Supervisor{
		log:          log,
		host:         runtime.HostFrom(cfg),
		stopTimeout:  stopTimeout,
		logLines:     logLines,
		bufs:         map[string]*ringBuffer{},
		treeHooks:    newTreeHooks(),
		pollInterval: 250 * time.Millisecond,
		portWait:     5 * time.Second,
		health:       &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}},
	}
}

// SetCatalog — действующий каталог планировщика (scheduler.Backend, Q17): супервизор держит только пути исходных
// файлов его моделей (runtime.CatalogSources) и передаёт их в Prepare (Host.Sources).
func (s *Supervisor) SetCatalog(catalog []config.Model) {
	src := runtime.CatalogSources(catalog)
	s.sources.Store(&src)
}

// Sources — пути исходных файлов моделей последнего каталога SetCatalog (копия; nil — каталога ещё не было).
func (s *Supervisor) Sources() []string {
	if p := s.sources.Load(); p != nil {
		return slices.Clone(*p)
	}
	return nil
}

// prepareLaunch — runtime.Prepare; тестовый шов (F12 П3).
var prepareLaunch = runtime.Prepare

// Start — §7.1 v3: (1) итог дочистки прошлого дерева; (2) свободный порт; (3) runtime.Prepare; (4) отдельная группа
// процессов до исполнения; (5) готовность по Launch.ReadyLoaded. Upstream.Kind = m.RT.Kind.
func (s *Supervisor) Start(ctx context.Context, m config.Model) (*scheduler.Upstream, error) {
	if err := s.awaitPrevious(ctx); err != nil {
		return nil, err
	}
	if err := s.refuse(m); err != nil {
		return nil, err
	}
	host := s.host
	host.Environ = os.Environ()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(host.Port))
	if err := s.waitPortFree(ctx, addr); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			// load_timeout истёк во время ожидания порта: это таймаут, а не port_busy (§7.2 п. 1).
			s.log.Error("llama-server start cancelled while waiting for port", "model", m.ID, "addr", addr, "err", err)
			return nil, &LoadError{Reason: "timeout", ExitCode: -1, Tail: []string{err.Error()}}
		}
		s.log.Error("llama-server port busy", "model", m.ID, "addr", addr, "err", err)
		return nil, &LoadError{Reason: "port_busy", ExitCode: -1, Tail: []string{err.Error()}}
	}
	// П3: исходники каталога, действующего в момент сверки, — после ожидания порта (Reconfigure мог прийти во время него).
	host.Sources = s.Sources()
	l, err := prepareLaunch(m, host)
	for _, bak := range l.Preserved {
		s.log.Warn("run file not written by the host preserved as backup", "model", m.ID, "path", bak)
	}
	if err != nil {
		return nil, s.refused(m, err)
	}
	attrs := []any{"model", m.ID, "runtime", m.RT.ID, "kind", m.RT.Kind}
	if m.RT.Kind == config.KindStrata {
		attrs = append(attrs, "source", l.Source, "derived", l.Derived, "overridden", l.Overridden, "dropped", l.Dropped)
	}
	s.log.Info("launch prepared", attrs...)
	p, err := s.spawn(ctx, m, l)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "http", Host: addr}
	if err := s.waitReady(ctx, p, u, l.ReadyLoaded); err != nil {
		return nil, err
	}
	s.log.Info("llama-server ready", "model", m.ID, "runtime", p.rt, "kind", p.kind, "pid", p.pid, "gen", p.gen,
		"load_ms", time.Since(p.since).Milliseconds())
	up := scheduler.NewUpstream(m.ID, u, p.pid, p.done)
	up.Kind = m.RT.Kind
	if m.RT.Kind == config.KindStrata {
		up.ContextLength = l.ContextLength
		up.Vision = l.Vision
	}
	return up, nil
}

// awaitPrevious — §7.1 п. 1: процесс прошлого запуска жив — ошибка «уже запущен»; вышел, а дерево дочищается —
// ждать итога дочистки (не дольше трёх попыток по stop_timeout); не подтверждено — ErrStopUnconfirmed.
func (s *Supervisor) awaitPrevious(ctx context.Context) error {
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	select {
	case <-p.exited:
	default:
		return fmt.Errorf("llama-server is already running (model %q, pid %d)", p.model, p.pid)
	}
	select {
	case <-p.cleaned:
	case <-ctx.Done():
		s.log.Error("start cancelled while the previous backend tree was being cleaned up", "model", p.model, "gen", p.gen)
		return scheduler.ErrStopUnconfirmed
	}
	if p.cleanErr != nil {
		return scheduler.ErrStopUnconfirmed
	}
	return nil
}

func (s *Supervisor) waitPortFree(ctx context.Context, addr string) error {
	deadline := time.Now().Add(s.portWait)
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			return ln.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is in use by another process: %v", addr, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s (last error: %v): %w", addr, err, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// refuse — отказ до Prepare (ПР11, §5.2): рантайм модели был недоступен при сборке каталога — runtime_unavailable
// (текст D8, если программа уже вернулась, иначе §5.2 с причиной). nil — запуск разрешён.
func (s *Supervisor) refuse(m config.Model) error {
	msg, refused := m.RT.Refusal()
	if !refused {
		return nil
	}
	s.log.Warn("launch refused", "model", m.ID, "runtime", m.RT.ID, "reason", config.RefusalReason, "key", "")
	return &LoadError{Reason: config.RefusalReason, ExitCode: config.RefusalExitCode, Tail: []string{msg}, Msg: msg}
}

// refused — ошибка runtime.Prepare как LoadError{prepare | runtime_unavailable} (§7.1 п. 3); процесс не запускался.
func (s *Supervisor) refused(m config.Model, err error) error {
	reason, key, msg := "prepare", "", err.Error()
	var re *runtime.Error
	if errors.As(err, &re) {
		if re.Reason != "" {
			reason = re.Reason
		}
		key = re.Key
	}
	attrs := []any{"model", m.ID, "runtime", m.RT.ID, "reason", reason, "key", key}
	if re != nil && re.Err != nil {
		attrs = append(attrs, "err", re.Err) // подробности (пути, системная ошибка) — только в журнал хоста (Q16)
	}
	s.log.Warn("launch refused", attrs...)
	return &LoadError{Reason: reason, ExitCode: -1, Tail: []string{msg}, Msg: msg}
}

// spawn создаёт отдельную группу процессов до исполнения программы и подключает оба потока вывода.
func (s *Supervisor) spawn(ctx context.Context, m config.Model, l runtime.Launch) (*proc, error) {
	redact, lookahead := argumentRedactor(m.RT.DefaultArgs, m.Args)
	cmd := exec.Command(l.Exe, l.Args...)
	cmd.Dir = l.Dir
	cmd.Env = l.Env
	spawnErr := func(err error) error {
		s.log.Error("llama-server spawn failed", "model", m.ID, "runtime", m.RT.ID, "kind", m.RT.Kind, "err", err)
		return &LoadError{Reason: "spawn", ExitCode: -1, Tail: []string{err.Error()}}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, spawnErr(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, spawnErr(err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	closePipes := func() {
		outR.Close()
		errR.Close()
	}

	// Stop при завершении хоста должен увидеть уже созданную группу или отменённый запуск.
	// Проверяем контекст и публикуем процесс под одной блокировкой с проверкой s.cur.
	s.mu.Lock()
	if s.cur != nil || ctx.Err() != nil {
		s.mu.Unlock()
		closePipes()
		outW.Close()
		errW.Close()
		if err := ctx.Err(); err != nil {
			return nil, &LoadError{Reason: "timeout", ExitCode: -1, Tail: []string{err.Error()}}
		}
		return nil, errors.New("llama-server is already running")
	}
	s.gen++
	gen := s.gen
	buf := s.bufs[m.ID]
	if buf == nil {
		buf = newRingBuffer(s.logLines)
		s.bufs[m.ID] = buf
	}
	tree, err := s.startTree(cmd)
	outW.Close()
	errW.Close()
	if err != nil {
		s.mu.Unlock()
		closePipes()
		return nil, spawnErr(err)
	}
	pid := cmd.Process.Pid
	p := &proc{cmd: cmd, model: m.ID, rt: m.RT.ID, kind: m.RT.Kind, pid: pid, since: time.Now(), gen: gen, processTree: tree,
		exited: make(chan struct{}), done: make(chan scheduler.ExitInfo, 1), cleaned: make(chan struct{})}
	buf.AddStart(fmt.Sprintf("--- start %s pid=%d gen=%d ---", time.Now().UTC().Format(time.RFC3339), p.pid, gen), m.RT.Kind)
	mark := buf.Mark()
	s.cur, s.last = p, m.ID
	s.mu.Unlock()

	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); readLines(outR, buf, redact, lookahead) }()
	go func() { defer readers.Done(); readLines(errR, buf, redact, lookahead) }()
	go s.wait(p, buf, mark, &readers)
	s.log.Info("llama-server started", "model", m.ID, "runtime", p.rt, "kind", p.kind, "pid", p.pid, "gen", gen)
	return p, nil
}

// argumentFlagRE — токен, который llama.cpp прочитает как имя флага: длинный флаг в kebab- или snake-написании
// (llama.cpp заменяет '_' на '-' у аргументов с "--", F2-D1), с "=value" или без, либо короткий "-x=...".
// Самостоятельный snake-токен после флага также рассматривается как возможное значение (F1-B1).
var argumentFlagRE = regexp.MustCompile(`^--[a-z0-9_-]+(=.*)?$|^-[^=]+=`)

// argumentRedactor скрывает длинные потенциально секретные значения default_args/args
// (пары flag value и --flag=value), включая -private-leading-secret и --Pr1vate_... .
// Числа и значения короче 8 байт сохраняются. Следующий флаг обрабатывается отдельно.
// Lowercase-токен вида --x_y после флага маскируется как возможное значение и также считается флагом:
// следующий токен рассматривается как его значение. Правило действует только при наличии '_' и без '='.
// Ограничение F3-D3: отдельное lowercase-значение вида --x-y считается флагом и не маскируется.
func argumentRedactor(argGroups ...[]string) (*strings.Replacer, int) {
	var values []string
	for _, args := range argGroups {
		for i := 0; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				if j := strings.IndexByte(a, '='); j >= 0 {
					a = a[j+1:]
				} else if i+1 < len(args) && !argumentFlagRE.MatchString(args[i+1]) {
					i++
					a = args[i]
				} else if i+1 < len(args) && strings.Contains(args[i+1], "_") && !strings.Contains(args[i+1], "=") {
					a = args[i+1]
				} else {
					continue
				}
			}
			if len(a) < 8 {
				continue
			}
			if _, err := strconv.ParseFloat(a, 64); err == nil || errors.Is(err, strconv.ErrRange) {
				continue
			}
			values = append(values, a)
		}
	}
	// Сначала длинные значения: короткое значение может быть префиксом секрета.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	var pairs []string
	lookahead := 0
	for _, value := range values {
		// Не укорачивать строку: иначе обрезанный конец lookahead может
		// сдвинуться в сохраняемый префикс и раскрыть часть следующего значения.
		mask := "[redacted]" + strings.Repeat("*", max(0, len(value)-len("[redacted]")))
		pairs = append(pairs, value, mask)
		lookahead = max(lookahead, len(value)-1)
	}
	return strings.NewReplacer(pairs...), lookahead
}

// readLines всегда дочитывает пайп, сохраняя только ограниченный префикс строки.
// Lookahead скрывает и значение, пересекающее границу обрезки в 2 КиБ.
func readLines(r *os.File, buf *ringBuffer, redact *strings.Replacer, lookahead int) {
	defer r.Close()
	br := bufio.NewReaderSize(r, 4096)
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 && len(line) < maxLineBytes+lookahead {
			line = append(line, chunk[:min(len(chunk), maxLineBytes+lookahead-len(line))]...)
		}
		if err != nil {
			if len(line) > 0 {
				buf.Add(redact.Replace(string(line)))
			}
			return
		}
		if !isPrefix {
			buf.Add(redact.Replace(strings.TrimRight(string(line), "\r")))
			line = line[:0]
		}
	}
}

// wait — выход процесса: событие выхода доставляется сразу (Upstream.Done), дерево дочищается параллельно (§7.2 v3);
// до подтверждения дочистки Status() сообщает прежний запуск.
func (s *Supervisor) wait(p *proc, buf *ringBuffer, mark uint64, readers *sync.WaitGroup) {
	_ = p.cmd.Wait()
	code := -1
	if p.cmd.ProcessState != nil {
		code = p.cmd.ProcessState.ExitCode()
	}
	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	select { // дочитать хвост; не дольше 1 с, если пайп унаследовал внук
	case <-drained:
	case <-time.After(time.Second):
	}
	p.info = scheduler.ExitInfo{Code: code, At: time.Now(), Tail: buf.Since(mark, 20, 4096)}
	close(p.exited)
	p.done <- p.info
	close(p.done)
	s.log.Info("llama-server exited", "model", p.model, "runtime", p.rt, "kind", p.kind, "pid", p.pid, "gen", p.gen, "exit_code", code)
	p.cleanErr = s.stopTree(context.Background(), p)
	close(p.cleaned)
}

// Stop останавливает всю группу запуска и подтверждает её выход, до трёх попыток по stop_timeout.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	p := s.cur
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	return s.stopTree(ctx, p)
}

func (s *Supervisor) stopTree(ctx context.Context, p *proc) error {
	p.treeMu.Lock()
	defer p.treeMu.Unlock()
	if p.treeDone {
		return nil
	}
	begin := time.Now()
	var active uint32
	// exited будит ожидание один раз — в момент выхода процесса; закрытый канал готов всегда, поэтому после
	// срабатывания он обнуляется, и дальше опрос идёт раз в treePoll (§7.2 v3).
	exited := p.exited
	for attempt := 1; attempt <= 3; attempt++ {
		s.terminateTree(p, attempt)
		deadline := time.Now().Add(s.stopTimeout)
		for {
			var empty bool
			empty, active = s.treeEmpty(p)
			if empty {
				s.treeStopped(p, time.Since(begin))
				return nil
			}
			if ctx.Err() != nil {
				s.log.Error("llama-server stop interrupted; exit not confirmed", "model", p.model, "pid", p.pid, "gen", p.gen)
				return scheduler.ErrStopUnconfirmed
			}
			if !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
			case <-exited:
				exited = nil
			case <-time.After(min(treePoll, time.Until(deadline))):
			}
		}
		s.log.Warn("backend tree did not exit within stop_timeout", "model", p.model, "pid", p.pid, "gen", p.gen,
			"attempt", attempt, "active", active)
	}
	s.log.Error("backend tree did not exit", "model", p.model, "gen", p.gen, "active", active)
	return scheduler.ErrStopUnconfirmed
}

// treeEmpty — завершились основной процесс и вся группа запуска.
func (s *Supervisor) treeEmpty(p *proc) (bool, uint32) {
	n, err := s.treeActive(p)
	if err != nil {
		s.log.Warn("job query failed", "model", p.model, "gen", p.gen, "err", err)
		return false, n
	}
	select {
	case <-p.exited:
		return n == 0, n
	default:
		return false, n
	}
}

// treeStopped — выход дерева подтверждён (вызывается под p.treeMu).
func (s *Supervisor) treeStopped(p *proc, waited time.Duration) {
	p.treeDone = true
	p.closeTree()
	s.mu.Lock()
	if s.cur == p {
		s.cur = nil
	}
	s.mu.Unlock()
	s.log.Info("backend tree stopped", "model", p.model, "gen", p.gen, "waited_ms", waited.Milliseconds())
}

func (s *Supervisor) Status() scheduler.BackendStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return scheduler.BackendStatus{}
	}
	return scheduler.BackendStatus{Running: true, Model: s.cur.model, PID: s.cur.pid, Since: s.cur.since}
}

// Logs — последние tail строк буфера модели; model "" — последняя запускавшаяся модель.
// ok == false — модель ещё не запускалась.
func (s *Supervisor) Logs(model string, tail int) ([]string, bool) {
	_, _, lines, ok := s.LogsOf(model, tail)
	return lines, ok
}

// LogsOf — Logs вместе с именем буфера (model "" — последняя запускавшаяся модель) и видом процесса, писавшего его
// последним: заголовок журнала движка (ПР10) относится к тому же буферу, что и хвост, и после выгрузки модели.
func (s *Supervisor) LogsOf(model string, tail int) (name, kind string, lines []string, ok bool) {
	s.mu.Lock()
	if model == "" {
		model = s.last
	}
	buf := s.bufs[model]
	s.mu.Unlock()
	if buf == nil {
		return model, "", nil, false
	}
	kind, lines = buf.Snapshot(tail) // вид и хвост — одним снимком буфера (Q19)
	return model, kind, lines, true
}

// ForgetLogs забывает буферы вывода имён ids (§6.8 спецификации v2: имена, удалённые из каталога), кроме буфера
// работающего процесса: его пишут горутины чтения вывода. Забыт буфер последней запускавшейся модели — Logs("")
// больше его не отдаёт.
func (s *Supervisor) ForgetLogs(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if s.cur != nil && s.cur.model == id {
			continue
		}
		delete(s.bufs, id)
		if s.last == id {
			s.last = ""
		}
	}
}
