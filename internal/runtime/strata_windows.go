package runtime

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

func prepareStrata(m config.Model, h Host) (Launch, error) {
	root, err := config.Canonical(m.RT.Dir)
	if err != nil {
		return Launch{}, &Error{
			Reason:  "runtime_unavailable",
			Message: fmt.Sprintf("runtime %q is not available: folder cannot be opened", m.RT.ID),
			Err:     err,
		}
	}
	workDir, err := config.Canonical(filepath.Join(root, "terminal", "current"))
	if err != nil {
		return Launch{}, &Error{
			Reason:  "runtime_unavailable",
			Message: fmt.Sprintf(`runtime %q is not available: terminal\current cannot be opened`, m.RT.ID),
			Err:     err,
		}
	}

	rc, err := kinds.ReadRunConfig(m.Path)
	if err != nil {
		return Launch{}, &Error{Reason: "prepare", Message: err.Error(), Err: err}
	}
	sources, err := sourceFileInfos(m, h)
	if err != nil {
		return Launch{}, err
	}
	subDir, configPath, sharedPath, namePath, err := runSubDir(h, m.ID)
	if err != nil {
		return Launch{}, err
	}
	engineLog := EngineLogPath(h, m.ID)
	res, err := kinds.Derive(rc, kinds.Input{
		Name:      m.ID,
		Port:      h.Port,
		EngineLog: engineLog,
		ModelArgs: m.Args,
	})
	if err != nil {
		var ref *kinds.Refusal
		if errors.As(err, &ref) {
			return Launch{}, &Error{Reason: "prepare", Key: ref.Key, Message: ref.Message, Err: err}
		}
		return Launch{}, &Error{Reason: "prepare", Message: err.Error(), Err: err}
	}

	preserved, err := writeRunFiles(subDir, configPath, sharedPath, namePath, m.ID, res.Config, h.LogDir, engineLog, h.LogMaxMiB, sources)
	if err != nil {
		return Launch{Preserved: preserved}, err
	}

	exe := filepath.Join(root, "terminal", "current", "python", "python.exe")
	args := []string{
		"-m", "serve.server",
		"--engine", "strata",
		"--config", configPath,
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(h.Port),
		"--parallel", "1",
	}
	return Launch{
		Exe:           exe,
		Args:          args,
		Dir:           workDir,
		Env:           StrataEnv(h.Environ, root),
		ReadyLoaded:   true,
		Source:        m.Path,
		Derived:       configPath,
		Overridden:    slices.Clone(res.Overridden),
		Dropped:       slices.Clone(res.Dropped),
		ContextLength: res.ContextLength,
		Vision:        res.Vision,
		Preserved:     preserved,
	}, nil
}
