package control

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime"
)

// ErrRuntimeNotRecognized — папка не подошла ни под один вид рантайма (§10.4, §10.7: 422 runtime_not_recognized).
var ErrRuntimeNotRecognized = errors.New("the folder is not a llama.cpp or Strata runtime")

// ErrDialogOpen — диалог выбора папки уже открыт (§10.5, §10.7: 409 dialog_open).
var ErrDialogOpen = errors.New("a folder dialog is already open on the PC")

// ErrDialogUnavailable — у контроллера нет диалога выбора папки (Options.PickFolder).
var ErrDialogUnavailable = errors.New("the folder dialog is not available")

// BrowseFolder — системный диалог выбора папки на ПК (§10.5, §12.3). Только сессия с ПК (§13.1): иначе ErrLocalOnly до
// открытия окна. Одновременно один диалог: второй вызов при открытом — ErrDialogOpen сразу, без очереди. ctx — контекст
// запроса: обрыв закрывает окно (PickFolder) и отбрасывает результат — ошибка ctx без пути. Путь — только подсказка для
// поля: при сохранении и probe он проходит PV10, как введённый вручную. Журнал — folder dialog без пути (§14).
func (c *Controller) BrowseFolder(ctx context.Context, a Actor, start string) (string, error) {
	if !a.Local {
		return "", ErrLocalOnly
	}
	if c.pickFolder == nil {
		return "", ErrDialogUnavailable
	}
	if !c.dialogMu.TryLock() {
		return "", ErrDialogOpen
	}
	defer c.dialogMu.Unlock()
	path, err := c.pickFolder(ctx, start)
	if ctx.Err() != nil {
		c.log.Info("folder dialog", "actor", a.Kind, "result", "cancelled")
		return "", ctx.Err()
	}
	if err != nil {
		c.log.Warn("folder dialog failed", "actor", a.Kind, "err", err)
		return "", err
	}
	result := "picked"
	if path == "" {
		result = "cancelled"
	}
	c.log.Info("folder dialog", "actor", a.Kind, "result", result)
	return path, nil
}

// RuntimeProbeView — ответ POST /api/admin/runtimes/probe (§10.4). ModelsDirs не nil.
type RuntimeProbeView struct {
	Kind, Dir, Version string
	Available          bool
	Problem            string
	SuggestedID        string   // имя папки по правилу имени рантайма, не занятое в каталоге
	ModelsDirs         []string // папки моделей по умолчанию (§5.3): strata — папка рантайма, llama — нет
	Found              int      // моделей или run-конфигов в папках по умолчанию (лимиты §9, срок probeWait)
	Already            string   // имя рантайма каталога с той же папкой и видом; "" — нет
}

// ProbeRuntime — что хост видит в папке (§10.4). Только сессия с ПК (§13.1): иначе ErrLocalOnly до обращения к диску.
// Путь — по PV10 (иначе *InvalidError с полем dir); папка не рантайм — ErrRuntimeNotRecognized. Ответ не содержит
// путей вне проверяемой папки: Dir — её канонический путь, Problem — kinds без значений путей вне папки.
func (c *Controller) ProbeRuntime(a Actor, dir string) (RuntimeProbeView, error) {
	if !a.Local {
		return RuntimeProbeView{}, ErrLocalOnly
	}
	canon, problem := config.PanelFolder(dir)
	if problem != "" {
		return RuntimeProbeView{}, &InvalidError{Details: []config.FieldError{{Field: "dir", Message: problem}}}
	}
	p := runtime.Detect(canon)
	if p.Kind == "" {
		return RuntimeProbeView{}, ErrRuntimeNotRecognized
	}
	cfg := c.live.Load()
	v := RuntimeProbeView{Kind: p.Kind, Dir: p.Dir, Version: p.Version, Available: p.Available, Problem: p.Problem,
		SuggestedID: suggestRuntimeID(filepath.Base(p.Dir), p.Kind, cfg.Runtimes), ModelsDirs: []string{}}
	for _, r := range cfg.Runtimes {
		if r.Kind == p.Kind && strings.EqualFold(r.Dir, p.Dir) {
			v.Already = r.ID
			break
		}
	}
	if p.Kind == config.KindStrata {
		v.ModelsDirs = []string{p.Dir}
		ctx, cancel := context.WithTimeout(context.Background(), probeWait)
		defer cancel()
		if res, err := c.runScanner.Scan(ctx, v.ModelsDirs); err == nil {
			v.Found = len(res.Files)
		}
	}
	return v, nil
}

var runtimeIDBad = regexp.MustCompile(`[^a-z0-9._-]+`)

// suggestRuntimeID — имя папки по правилу имени рантайма (§5.1: ^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$) в нижнем регистре:
// недопустимые символы — "-", начало — с буквы или цифры, не длиннее 32; пустое — вид. Занятое имя получает
// суффикс -2, -3, …
func suggestRuntimeID(folder, kind string, rts []config.Runtime) string {
	base := runtimeIDBad.ReplaceAllString(strings.ToLower(folder), "-")
	base = strings.TrimLeft(base, "._-")
	if len(base) > 32 {
		base = base[:32]
	}
	if base == "" {
		base = kind
	}
	taken := func(id string) bool {
		for _, r := range rts {
			if r.ID == id {
				return true
			}
		}
		return false
	}
	id := base
	for n := 2; taken(id); n++ {
		suffix := fmt.Sprintf("-%d", n)
		id = base
		if len(id)+len(suffix) > 32 {
			id = id[:32-len(suffix)]
		}
		id += suffix
	}
	return id
}

// probeWait — срок подсчёта run-конфигов в probe (§10.4).
const probeWait = 5 * time.Second
