package gateway

import (
	"context"
	"time"

	"github.com/strigov/strigov-locallm/internal/control"
	"github.com/strigov/strigov-locallm/internal/gguf"
)

// stateJSON — тело GET /api/admin/state (§9.5 v2, §10.6 v3): поля /api/status, pause_saved, restart_required, config,
// models и runtimes.
func (s *server) stateJSON(ctx context.Context, v control.StateView, now time.Time) map[string]any {
	body := s.statusBody(ctx, v.Snap, now)
	body["pause_saved"] = v.PauseSaved
	body["restart_required"] = v.Snap.RestartRequired()
	body["config"] = map[string]any{"mode": v.Cfg.ModelsMode, "models_file": v.Cfg.ModelsFile,
		"applied_etag": nullString(v.AppliedETag), "disk_etag": nullString(v.DiskETag), "out_of_sync": v.OutOfSync}
	body["models"] = s.stateModels(v, now)
	runtimes := make([]any, 0, len(v.Cfg.Runtimes))
	for _, r := range v.Cfg.Runtimes {
		runtimes = append(runtimes, map[string]any{"id": r.ID, "kind": r.Kind, "available": r.Available})
	}
	body["runtimes"] = runtimes
	return body
}

// stateModels — модели каталога автомата и их варианты из применённого каталога (§10.6 v3): статус §6.8,
// context_length из eff(m); next — значения def(m) после перезапуска, если работающий процесс запущен не с ними.
func (s *server) stateModels(v control.StateView, now time.Time) []any {
	sn := v.Snap
	out := make([]any, 0, len(sn.Catalog))
	for _, d := range sn.Catalog {
		st := sn.ModelStatus(d.ID, now)
		ctxLen := eff(sn, d).ContextLength
		var failed, next any
		if f, ok := sn.Failed[d.ID]; ok && f.Active(now) {
			failed = map[string]any{"exit_code": f.ExitCode, "message": f.Message, "retry_in_ms": f.Until.Sub(now).Milliseconds()}
		}
		if sn.Running.ID == d.ID && !sn.Running.SameLaunch(d) {
			next = map[string]any{"context_length": d.ContextLength, "input_modalities": modalities(d)}
		}
		item := func(id, variant string) map[string]any {
			return map[string]any{
				"id": id, "base": d.Base, "profile": d.Profile,
				"runtime": d.RT.ID, "kind": d.RT.Kind, "launch": d.ID, "variant": variant,
				"status": st, "context_length": ctxLen,
				"default": id == v.Cfg.Swap.DefaultModel, "failed": failed, "next": next,
			}
		}
		out = append(out, item(d.ID, ""))
		if lm, ok := v.Cfg.Model(d.ID); ok {
			for _, vr := range lm.Variants {
				out = append(out, item(vr.ID, vr.Name))
			}
		}
	}
	return out
}

// modelsViewJSON — тело GET /api/admin/models (§9.5 v2, §10.2 v3). Срезы вида не nil: в JSON — [], а не null.
func modelsViewJSON(v control.ModelsView) map[string]any {
	models := make([]any, 0, len(v.Models))
	for _, m := range v.Models {
		profiles := make([]any, 0, len(m.Profiles))
		for _, p := range m.Profiles {
			profiles = append(profiles, map[string]any{"name": p.Name, "args": p.Args, "hand_only": p.HandOnly})
		}
		variants := make([]any, 0, len(m.Variants))
		for _, v := range m.Variants {
			var entries any
			if v.Entries != nil {
				entries = *v.Entries
			}
			variants = append(variants, map[string]any{"name": v.Name, "logit_bias_file": v.LogitBiasFile,
				"entries": entries, "hand_only": v.HandOnly, "problem": v.Problem})
		}
		var info any
		switch {
		case m.StrataInfo != nil:
			info = map[string]any{"kind": "strata", "model_name": m.StrataInfo.ModelName, "context": m.StrataInfo.Context,
				"vision": m.StrataInfo.Vision}
		case m.Info != nil:
			info = infoJSON(m.Info)
		}
		models = append(models, map[string]any{"id": m.ID, "runtime": m.Runtime, "kind": m.Kind, "path": m.Path,
			"path_hand_only": m.PathHandOnly, "args": m.Args, "args_hand_only": m.ArgsHandOnly, "profiles": profiles,
			"variants": variants, "hand_only_reasons": m.HandOnlyReasons, "info": info, "warnings": m.Warnings})
	}
	runtimes := make([]any, 0, len(v.Runtimes))
	for _, r := range v.Runtimes {
		var def any
		if r.DefaultArgs != nil {
			def = *r.DefaultArgs
		}
		runtimes = append(runtimes, map[string]any{"id": r.ID, "kind": r.Kind, "dir": r.Dir, "exe": r.Exe,
			"models_dirs": r.ModelsDirs, "default_args": def, "implicit": r.Implicit, "available": r.Available,
			"stale": r.Stale, "problem": r.Problem, "version": r.Version, "models": r.Models})
	}
	return map[string]any{"version": v.Version, "local": v.Local, "mode": v.Mode, "models_file": v.ModelsFile,
		"models_dirs": v.ModelsDirs, "default_args": v.DefaultArgs, "builtin_default_args": v.BuiltinDefaultArgs,
		"default_model": v.DefaultModel, "out_of_sync": v.OutOfSync, "disk_errors": v.DiskErrors,
		"models": models, "runtimes": runtimes}
}

// infoJSON — заголовок GGUF модели (§8.3) для GET /api/admin/models.
func infoJSON(i *gguf.Info) map[string]any {
	return map[string]any{"kind": i.Kind, "architecture": i.Architecture, "name": i.Name,
		"context_train": i.ContextTrain, "split_count": i.SplitCount, "size_bytes": i.Size, "partial": i.Partial}
}

// scanFilesJSON — файлы .gguf поиска (§9.5 v2). У файла error всегда "": ошибки чтения приходят в errors.
func scanFilesJSON(fs []control.ScanFile) []any {
	files := make([]any, 0, len(fs))
	for _, f := range fs {
		mmproj := f.MMProj
		if mmproj == nil {
			mmproj = []string{}
		}
		files = append(files, map[string]any{"path": f.Path, "size_bytes": f.Info.Size, "kind": f.Info.Kind,
			"architecture": f.Info.Architecture, "name": f.Info.Name, "context_train": f.Info.ContextTrain,
			"split_count": f.Info.SplitCount, "shards_ok": f.ShardsOK, "mmproj": mmproj, "used_by": f.UsedBy,
			"error": ""})
	}
	return files
}

func scanErrorsJSON(es []gguf.ScanError) []any {
	errs := make([]any, 0, len(es))
	for _, e := range es {
		errs = append(errs, map[string]any{"path": e.Path, "message": e.Message})
	}
	return errs
}

// scanJSON — тело GET /api/admin/scan (§9.5 v2, §9 v3): прежние поля — объединение по рантаймам; runtimes — группы
// (id, kind, files, configs, errors, truncated).
func scanJSON(v control.ScanView) map[string]any {
	groups := make([]any, 0, len(v.Runtimes))
	for _, g := range v.Runtimes {
		configs := make([]any, 0, len(g.Configs))
		for _, c := range g.Configs {
			configs = append(configs, map[string]any{"path": c.Path, "model_name": c.ModelName, "shape_title": c.ShapeTitle,
				"context_length": c.ContextLength, "vision": c.Vision, "used_by": c.UsedBy, "warning": c.Warning, "error": ""})
		}
		groups = append(groups, map[string]any{"id": g.ID, "kind": g.Kind, "roots": g.Roots, "files": scanFilesJSON(g.Files),
			"configs": configs, "errors": scanErrorsJSON(g.Errors), "truncated": g.Truncated})
	}
	return map[string]any{"roots": v.Roots, "truncated": v.Truncated, "elapsed_ms": v.Elapsed.Milliseconds(),
		"files": scanFilesJSON(v.Files), "errors": scanErrorsJSON(v.Errors), "runtimes": groups}
}
