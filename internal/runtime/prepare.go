//go:build windows || darwin || linux

package runtime

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

// Prepare строит запуск только из m (включая m.RT) и h (§4.4, §6, §7.1).
func Prepare(m config.Model, h Host) (Launch, error) {
	if err := checkAvailable(m.RT); err != nil {
		return Launch{}, err
	}
	if err := checkSourcesOutsideHostDirs(m, h); err != nil {
		return Launch{}, err
	}
	switch m.RT.Kind {
	case kinds.KindLlama:
		return prepareLlama(m, h), nil
	case kinds.KindStrata:
		return prepareStrata(m, h)
	default:
		return Launch{}, &Error{Reason: "prepare", Message: fmt.Sprintf("unsupported runtime kind %q", m.RT.Kind)}
	}
}

// checkSourcesOutsideHostDirs — общее правило §6.2: исходные файлы модели любого вида (run-конфиг Strata, файлы
// списков смещений вариантов) не лежат в служебных папках хоста — каталоге run и папке журналов.
func checkSourcesOutsideHostDirs(m config.Model, h Host) error {
	dirs := []string{h.RunDir, h.LogDir}
	for _, p := range m.SourcePaths() {
		if config.InsideHostDir(p, dirs) {
			return &Error{Reason: "prepare", Message: config.MsgHostDirFile}
		}
	}
	return nil
}

// CatalogSources — пути исходных файлов всех моделей каталога (config.Model.SourcePaths каждой, без повторов) для Host.Sources:
// назначения записи, удаления и ротации в Prepare сверяются по идентичности и с ними (Q17).
func CatalogSources(ms []config.Model) []string {
	var out []string
	for _, m := range ms {
		for _, p := range m.SourcePaths() {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

func checkAvailable(rt config.RuntimeSpec) error {
	if rt.Kind == "" {
		return &Error{Reason: "prepare", Message: "model runtime is not specified"}
	}
	ok, problem := kinds.Check(rt.Kind, rt.Dir, rt.Exe, config.Canonical)
	if ok && rt.Kind == kinds.KindLlama {
		if !kinds.IsExecutable(rt.Argv0) {
			exe := rt.Exe
			if exe == "" {
				exe = kinds.LlamaExe
			}
			ok, problem = false, exe+" not found at runtime executable path"
		}
	}
	if !rt.Available {
		if !ok {
			return &Error{
				Reason:  "runtime_unavailable",
				Message: fmt.Sprintf("runtime %q is not available: %s", rt.ID, problem),
			}
		}
		return &Error{
			Reason:  "runtime_unavailable",
			Message: fmt.Sprintf("runtime %q was not available when the models were applied; apply the models file again", rt.ID),
		}
	}
	if !ok {
		return &Error{
			Reason:  "runtime_unavailable",
			Message: fmt.Sprintf("runtime %q is not available: %s", rt.ID, problem),
		}
	}
	return nil
}

func prepareLlama(m config.Model, h Host) Launch {
	args := make([]string, 0, len(m.RT.DefaultArgs)+len(m.Args)+6)
	args = append(args, m.RT.DefaultArgs...)
	args = append(args, m.Args...)
	args = append(args, "-m", m.Path, "--host", "127.0.0.1", "--port", strconv.Itoa(h.Port))
	return Launch{
		Exe:         m.RT.Argv0,
		Args:        args,
		Dir:         m.RT.Dir,
		Env:         FilterLlamaEnv(h.Environ),
		ReadyLoaded: false,
	}
}
