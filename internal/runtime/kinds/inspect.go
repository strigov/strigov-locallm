package kinds

// Inspection — то, что сборка каталога берёт из run-конфига модели Strata (§6.6, §10.2).
type Inspection struct {
	ContextLength int      // последний --max-context итогового списка; 0 — флага нет
	Vision        bool     // в run-конфиге есть объект vision
	Warnings      []string // context_not_pinned, topology_unsupported, override_not_applied — в этом порядке
}

// Inspect разбирает run-конфиг с переопределениями модели и профиля для сборки каталога. Отказы, которые Derive дал
// бы при запуске, здесь — предупреждения; ошибка — только у неверных переопределений и --max-context.
func Inspect(rc *RunConfig, modelArgs, profileArgs []string) (Inspection, error) {
	p, err := build(rc, modelArgs, profileArgs)
	if err != nil {
		return Inspection{}, err
	}
	ins := Inspection{ContextLength: p.ctx, Vision: p.vision}
	if !p.pinned {
		ins.Warnings = append(ins.Warnings, WarnContextNotPinned)
	}
	if p.topo != nil {
		ins.Warnings = append(ins.Warnings, p.topo.Warning)
	}
	if p.draft != nil {
		ins.Warnings = append(ins.Warnings, p.draft.Warning)
	}
	return ins, nil
}
