package control

import (
	"context"
	"fmt"

	"github.com/strigov/strigov-locallm/internal/config"
	"github.com/strigov/strigov-locallm/internal/gguf"
)

// headerGet — чтение заголовка через кэш; точка подмены (тесты пакета).
var headerGet = (*gguf.Cache).Get

// headerFunc — функция чтения заголовков: Options.HeaderGet, иначе пакетная headerGet в момент вызова.
type headerFunc = func(*gguf.Cache, context.Context, string) (gguf.Info, error)

func (c *Controller) headerFunc() headerFunc {
	if c.headerGet != nil {
		return c.headerGet
	}
	return headerGet
}

// cacheGet — cache.Get, ожидание которого целиком ограничено ctx. Cache.Get выполняет Canonical и os.Stat до
// проверки ctx, а на недоступном сетевом пути они висят в системном вызове: без этого запрос (а у PUT и «Применить
// файл» — и modelsMu) держался бы дольше warnTimeout. Брошенный вызов завершится сам; после срока новые вызовы не
// начинаются, поэтому на один запрос висит не больше одного вызова.
func cacheGet(ctx context.Context, get headerFunc, cache *gguf.Cache, path string) (gguf.Info, error) {
	if err := ctx.Err(); err != nil {
		return gguf.Info{}, err
	}
	type got struct {
		info gguf.Info
		err  error
	}
	ch := make(chan got, 1)
	go func() {
		info, err := get(cache, ctx, path)
		ch <- got{info, err}
	}()
	select {
	case g := <-ch:
		return g.info, g.err
	case <-ctx.Done():
		return gguf.Info{}, ctx.Err()
	}
}

// mmprojValues — номера значений --mmproj и -mm в args (элемент после флага).
func mmprojValues(args []string) []int {
	var out []int
	for k := 0; k+1 < len(args); k++ {
		if args[k] == "--mmproj" || args[k] == "-mm" {
			out = append(out, k+1)
			k++
		}
	}
	return out
}

type checkedModel struct {
	group    []config.Model // базовая модель и профили в порядке §5.4, часть неизменяемого каталога
	info     *gguf.Info
	warnings []config.FieldError
}

// checkModels — заголовок и предупреждения §8.4 для каждой модели документа. Даже при попадании в кэш
// Cache.Get проверяет путь на диске. В рамках запроса берём один результат на путь для info и всех проверок,
// в том числе для общих проекторов. При истечении срока уже полученные заголовки остаются в ответе.
func (c *Controller) checkModels(ctx context.Context, cfg *config.Config) []checkedModel {
	type header struct {
		info gguf.Info
		err  error
	}
	headers := make(map[string]header)
	get := c.headerFunc()
	read := func(path string) (gguf.Info, error) {
		h, ok := headers[path]
		if !ok {
			h.info, h.err = cacheGet(ctx, get, c.cache, path)
			headers[path] = h
		}
		return h.info, h.err
	}
	var n int
	if cfg.ModelsDoc != nil {
		n = len(cfg.ModelsDoc.Models)
	}
	out := make([]checkedModel, n)
	models := cfg.Models
	for i := range out {
		out[i].warnings = []config.FieldError{}
		if len(models) == 0 {
			continue
		}
		end := 1
		for end < len(models) && models[end].Profile != "" {
			end++
		}
		out[i].group, models = models[:end:end], models[end:]
		if c.cache != nil && config.ReadsGGUF(out[i].group[0]) {
			out[i].info, out[i].warnings = modelWarnings(ctx, read, i, out[i].group)
		}
	}
	return out
}

// modelWarnings — предупреждения одной модели документа i. Не дождались заголовка — предупреждения о файле нет.
func modelWarnings(ctx context.Context, read func(string) (gguf.Info, error), i int, group []config.Model) (*gguf.Info, []config.FieldError) {
	out := []config.FieldError{}
	add := func(field, msg string) { out = append(out, config.FieldError{Field: field, Message: msg}) }
	base := group[0]
	pf := fmt.Sprintf("models[%d]", i)
	info, err := read(base.Path)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			add(pf+".path", "cannot read the GGUF header: "+err.Error())
		}
	case info.Kind == "mmproj":
		add(pf+".path", "file is a projector (mmproj), not a model")
	case info.Kind == "adapter":
		add(pf+".path", "file is an adapter, not a model")
	}
	if err == nil && info.ContextTrain > 0 {
		for j, m := range group {
			if j > 0 && m.ContextLength == base.ContextLength {
				continue // то же значение уже названо у базового варианта
			}
			if int64(m.ContextLength) > info.ContextTrain {
				field := pf + ".args"
				if j > 0 {
					field = fmt.Sprintf("%s.profiles[%d].args", pf, j-1)
				}
				add(field, fmt.Sprintf("context length is larger than the model's training context (%d)", info.ContextTrain))
			}
		}
	}
	nBase := len(base.Args)
	for j, m := range group {
		for _, k := range mmprojValues(m.Args) {
			field := fmt.Sprintf("%s.args[%d]", pf, k)
			if j > 0 {
				if k < nBase {
					continue // значение из args модели проверено у базового варианта
				}
				field = fmt.Sprintf("%s.profiles[%d].args[%d]", pf, j-1, k-nBase)
			}
			pinfo, perr := read(m.Args[k])
			switch {
			case perr != nil:
				if ctx.Err() == nil {
					add(field, "--mmproj: cannot read the GGUF header: "+perr.Error())
				}
			case pinfo.Kind != "mmproj":
				add(field, "--mmproj: file is not a projector (mmproj)")
			}
		}
	}
	if err != nil {
		return nil, out
	}
	return &info, out
}

// ggufPaths — пути моделей и значений --mmproj каталога cfg (раскрытые), без повторов; только моделей, для которых
// config.ReadsGGUF (ПР8).
func ggufPaths(cfg *config.Config) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, m := range cfg.Models {
		if !config.ReadsGGUF(m) {
			continue
		}
		add(m.Path)
		for _, k := range mmprojValues(m.Args) {
			add(m.Args[k])
		}
	}
	return out
}

// Warm — фоновое чтение заголовков путей next, которых нет в old (§8.3; шаг 7 §4.7 — old == nil, все пути каталога).
func (c *Controller) Warm(old, next *config.Config) {
	if c.cache == nil || next == nil {
		return
	}
	seen := map[string]bool{}
	if old != nil {
		for _, p := range ggufPaths(old) {
			seen[p] = true
		}
	}
	var paths []string
	for _, p := range ggufPaths(next) {
		if !seen[p] {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return
	}
	get := c.headerFunc()
	go func() {
		for _, p := range paths {
			_, _ = get(c.cache, context.Background(), p)
		}
	}()
}
