//go:build windows || darwin || linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// DefaultScanLimits — лимиты поиска run-конфигов (§9): глубина 3, файлов 200; общие лимиты записей и времени — как у gguf.
var DefaultScanLimits = gguf.Limits{
	Depth:   3,
	Entries: gguf.DefaultLimits.Entries,
	Files:   200,
	Workers: gguf.DefaultLimits.Workers,
	Timeout: gguf.DefaultLimits.Timeout,
}

// ScanRunConfig — найденный run-конфиг Strata (§9).
type ScanRunConfig struct {
	Path          string
	ModelName     string
	ShapeTitle    string
	ContextLength int
	Vision        bool
	Warning       string // "" или kinds.WarnTopologyUnsupported ("topology_unsupported")
}

// ScanError — ошибка чтения каталога или разбора run-конфига; Message не содержит пути.
type ScanError struct {
	Path, Message string
}

// ScanResult — итог поиска run-конфигов. Срезы общие для всех ожидающих одного вызова: не изменять.
type ScanResult struct {
	Files     []ScanRunConfig
	Errors    []ScanError
	Truncated bool
}

// RunScanner — поиск run-конфигов Strata в папках моделей (§9). Одновременные вызовы объединяются только при том же
// упорядоченном наборе канонических корней.
type RunScanner struct {
	limits   gguf.Limits
	now      func() time.Time
	readFile func(path string) (ScanRunConfig, error)

	mu      sync.Mutex
	calls   map[string]*scanCall
	started int
	joined  int
}

type scanCall struct {
	key  string
	done chan struct{}
	res  ScanResult
}

// NewRunScanner создаёт RunScanner с лимитами §9 (неположительные поля заменяются на DefaultScanLimits; глубина и число
// файлов ограничены сверху пределами §9).
func NewRunScanner(l gguf.Limits, now func() time.Time) *RunScanner {
	if now == nil {
		now = time.Now
	}
	if l.Depth <= 0 || l.Depth > DefaultScanLimits.Depth {
		l.Depth = DefaultScanLimits.Depth
	}
	if l.Entries <= 0 {
		l.Entries = DefaultScanLimits.Entries
	}
	if l.Files <= 0 || l.Files > DefaultScanLimits.Files {
		l.Files = DefaultScanLimits.Files
	}
	if l.Workers <= 0 {
		l.Workers = DefaultScanLimits.Workers
	}
	if l.Timeout <= 0 {
		l.Timeout = DefaultScanLimits.Timeout
	}
	return &RunScanner{
		limits:   l,
		now:      now,
		readFile: readRunConfigForScan,
		calls:    map[string]*scanCall{},
	}
}

// lstatRoot и runRootsKey — файловые этапы подготовки корней (os.Lstat, config.RootsKey); точки подмены тестов
// (зависший сетевой путь).
var (
	lstatRoot   = os.Lstat
	runRootsKey = config.RootsKey
)

// rootPrep — корни после подготовки: годные для обхода, ошибки отклонённых и ключ объединения.
type rootPrep struct {
	safe []string
	errs []ScanError
	key  string
}

// prepareRoots отклоняет недоступные корни и корни-точки повторной обработки (Q11) и считает ключ годных.
func prepareRoots(roots []string, lstat func(string) (os.FileInfo, error), keyOf func([]string) string) rootPrep {
	var p rootPrep
	for _, r := range roots {
		fi, err := lstat(r)
		if err != nil {
			p.errs = append(p.errs, ScanError{Path: r, Message: gguf.UnwrapPath(err).Error()})
			continue
		}
		if gguf.IsReparse(fi) {
			p.errs = append(p.errs, ScanError{Path: r, Message: "root folder is a reparse point"})
			continue
		}
		p.safe = append(p.safe, r)
	}
	if len(p.safe) > 0 {
		p.key = keyOf(p.safe)
	}
	return p
}

// Scan обходит корни в поисках strata-*.json (§9). Одновременный вызов присоединяется только при том же упорядоченном
// наборе канонических корней; корни, замещённые точкой повторной обработки, отклоняются до объединения (Q11).
func (s *RunScanner) Scan(ctx context.Context, roots []string) (ScanResult, error) {
	if err := ctx.Err(); err != nil { // завершённый ctx — сразу, без присоединения к обходу
		return ScanResult{}, err
	}
	// os.Lstat и Canonical корней без ctx могут висеть на пропавшем сетевом корне: подготовка — в горутине над копией
	// корней и захваченными функциями этапов, ожидание — до ctx.
	pc := make(chan rootPrep, 1)
	roots, lstat, keyOf := slices.Clone(roots), lstatRoot, runRootsKey
	go func() { pc <- prepareRoots(roots, lstat, keyOf) }()
	var p rootPrep
	select {
	case p = <-pc:
	case <-ctx.Done():
		return ScanResult{}, ctx.Err()
	}
	safeRoots, rootErrs, key := p.safe, p.errs, p.key
	if len(safeRoots) == 0 {
		return ScanResult{Errors: rootErrs}, nil
	}
	s.mu.Lock()
	c := s.calls[key]
	if c == nil {
		c = &scanCall{key: key, done: make(chan struct{})}
		s.calls[key] = c
		s.started++
		go s.run(c, safeRoots)
	} else {
		s.joined++
	}
	s.mu.Unlock()
	select {
	case <-c.done:
		if len(rootErrs) == 0 {
			return c.res, nil
		}
		res := c.res
		res.Errors = append(rootErrs, res.Errors...)
		return res, nil
	case <-ctx.Done():
		return ScanResult{}, ctx.Err()
	}
}

func (s *RunScanner) run(c *scanCall, roots []string) {
	files, walkErrs, truncated, deadline := gguf.WalkDirs(s.limits, s.now, roots, isRunConfigName)
	var res ScanResult
	res.Truncated = truncated
	for _, e := range walkErrs {
		res.Errors = append(res.Errors, ScanError{Path: e.Path, Message: e.Message})
	}

	type readResult struct {
		item ScanRunConfig
		err  error
		read bool
	}
	results := make([]readResult, len(files))
	expired := func() bool { return !s.now().Before(deadline) }
	gguf.ReadFiles(files, s.limits.Workers, expired, func(i int, path string) {
		item, err := s.readFile(path)
		results[i] = readResult{item: item, err: err, read: true}
	})
	for i, p := range files {
		r := results[i]
		if !r.read {
			res.Truncated = true
			continue
		}
		if r.err != nil {
			res.Errors = append(res.Errors, ScanError{Path: p, Message: gguf.UnwrapPath(r.err).Error()})
			continue
		}
		res.Files = append(res.Files, r.item)
	}

	c.res = res
	s.mu.Lock()
	delete(s.calls, c.key)
	s.mu.Unlock()
	close(c.done)
}

func isRunConfigName(name string) bool {
	low := strings.ToLower(name)
	return strings.HasPrefix(low, "strata-") &&
		strings.HasSuffix(low, ".json") &&
		!strings.HasSuffix(low, ".shared-settings.json")
}

func readRunConfigForScan(path string) (ScanRunConfig, error) {
	abs := path
	if p, err := filepath.Abs(path); err == nil {
		abs = p
	}
	rc, err := kinds.ReadRunConfig(abs)
	if err != nil {
		return ScanRunConfig{}, err
	}
	ins, err := kinds.Inspect(rc, nil, nil)
	if err != nil {
		return ScanRunConfig{}, err
	}
	warn := ""
	if slices.Contains(ins.Warnings, kinds.WarnTopologyUnsupported) {
		warn = kinds.WarnTopologyUnsupported
	}
	return ScanRunConfig{
		Path:          path,
		ModelName:     rc.ModelName,
		ShapeTitle:    rc.ShapeTitle,
		ContextLength: ins.ContextLength,
		Vision:        ins.Vision,
		Warning:       warn,
	}, nil
}
