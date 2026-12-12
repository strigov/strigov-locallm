package kinds

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Input — значения хоста для производного конфига имени запуска (§6.3).
type Input struct {
	Name        string   // имя запуска: единственный псевдоним (aliases)
	Port        int      // llama.port
	EngineLog   string   // путь журнала движка (§6.2)
	ModelArgs   []string // переопределения модели (§6.4)
	ProfileArgs []string // переопределения профиля
}

// Result — производный конфиг и сведения для журнала (§14, строка launch prepared) и каталога (§6.6).
type Result struct {
	Config        []byte   // производный конфиг (JSON)
	Args          []string // итоговый список §6.4 — ключ args производного конфига
	Overridden    []string // имена флагов из переопределений модели и профиля
	Dropped       []string // имена удалённых ключей (в порядке файла), затем групп флагов
	ContextLength int      // последний --max-context итогового списка; 0 — флага нет
	Vision        bool     // в run-конфиге есть объект vision
}

// Refusal — отказ до запуска процесса (LoadError{prepare}): ключ run-конфига или имя флага и текст §6.3/§6.4.
// Warning — предупреждение, которое тот же отказ даёт при сборке каталога (§10.2).
type Refusal struct {
	Key, Message, Warning string
}

func (r *Refusal) Error() string { return r.Message }

// Предупреждения модели Strata в каталоге (§10.2).
const (
	WarnContextNotPinned    = "context_not_pinned"
	WarnTopologyUnsupported = "topology_unsupported"
	WarnOverrideNotApplied  = "override_not_applied"
)

const (
	topologyText = "run config needs several GPUs or card roles (%s); locallm-host runs one GPU"
	visionText   = "run config puts the image encoder on another GPU (%s); locallm-host runs one GPU"
)

func topoRefusal(key string) *Refusal {
	return &Refusal{Key: key, Message: fmt.Sprintf(topologyText, key), Warning: WarnTopologyUnsupported}
}

func visionRefusal(key string) *Refusal {
	return &Refusal{Key: key, Message: fmt.Sprintf(visionText, key), Warning: WarnTopologyUnsupported}
}

// droppedKeys — ключи run-конфига, которые производный конфиг не несёт (§6.3); сравнение без учёта регистра, плюс все
// ключи с префиксом before_load. Ключи MCP прочитаны в terminal\current\serve\mcp.py (hub_from_config — строка 762,
// settings_from — 740) и server.py Terminal 0.1.75.0 и 0.1.75.2; при обновлении Strata список перечитывается.
var droppedKeys = map[string]bool{
	"user_args": true, "args_written": true,
	"api_key": true, "api_keys": true, "telemetry_read_key": true,
	"cors_origins": true, "trusted_origins": true, "allowed_hosts": true,
	"strict_model": true, "idle_unload_s": true, "lazy_load": true, "min_free_vram_mib": true,
	"mcp_servers": true, "mcpservers": true, "mcp": true,
	"slot_save_path": true, "api_monitor": true,
	"parallel": true, "layer_split": true, "gpu_order": true,
}

// multiCardFlags — флаги движка, которые задают другую карту в обход gpu (§6.3).
var multiCardFlags = []string{"--peer-device", "--expert-cache-device1", "--expert-cache-device2", "--expert-cache-device3", "--layer-split"}

// cardVars — переменные окружения, которыми процессы выбирают карты (§6.3).
var cardVars = []string{"CUDA_VISIBLE_DEVICES", "HIP_VISIBLE_DEVICES", "ROCR_VISIBLE_DEVICES", "ZE_AFFINITY_MASK", "ONEAPI_DEVICE_SELECTOR"}

// plan — итог разбора run-конфига с переопределениями.
type plan struct {
	final        []string
	overridden   []string
	droppedFlags []string
	pinned       bool // --max-context есть в args модели или профиля
	ctx          int
	vision       bool
	topo         *Refusal
	draft        *Refusal
	specK        int // > 0 — значение qwen4_mtp_spec производного конфига
}

func build(rc *RunConfig, model, profile []string) (*plan, error) {
	mg, err := ParseOverrides(model)
	if err != nil {
		return nil, fmt.Errorf("model args: %w", err)
	}
	pg, err := ParseOverrides(profile)
	if err != nil {
		return nil, fmt.Errorf("profile args: %w", err)
	}
	p := &plan{}
	var base []string
	base, p.droppedFlags = Base(rc)
	p.final, p.overridden = applyOverrides(base, mg, pg)
	for _, g := range append(append([][]string{}, mg...), pg...) {
		if g[0] == "--max-context" {
			p.pinned = true
		}
	}
	if p.ctx, err = contextOf(p.final); err != nil {
		return nil, err
	}
	if v, ok := pyValue(rc.raw["vision"]); ok {
		_, p.vision = v.(map[string]any)
	}
	p.topo = topology(rc, p.final)
	p.specK, p.draft = draftRule(rc, p.final, append(mg, pg...))
	return p, nil
}

// contextOf — значение последнего --max-context (§6.6): положительное целое; флага нет — 0.
func contextOf(args []string) (int, error) {
	var last []string
	for _, g := range groups(args) {
		if g[0] == "--max-context" {
			last = g
		}
	}
	if last == nil {
		return 0, nil
	}
	if len(last) != 2 {
		return 0, fmt.Errorf("--max-context: needs exactly one value")
	}
	v, err := strconv.Atoi(last[1])
	if err != nil || v <= 0 || strings.TrimLeft(last[1], "0123456789") != "" {
		return 0, fmt.Errorf("--max-context: the value must be a positive whole number")
	}
	return v, nil
}

// gpuList — gpu_list() сервера (serve/server_parts/engines.py, _gpu_numbers): номера карт из gpu; ok == false, если
// значение не разбирается (сервер упал бы на int()).
func gpuList(raw json.RawMessage) ([]int, bool) {
	v, present := pyValue(raw)
	if !present || v == nil {
		return nil, true
	}
	var items []string
	switch x := v.(type) {
	case []any:
		for _, it := range x {
			items = append(items, pyStr(it))
		}
	case string:
		if x == "" {
			return nil, true
		}
		items = strings.Split(x, ",")
	default:
		items = []string{pyStr(x)}
	}
	var out []int
	for _, it := range items {
		if strings.TrimSpace(it) == "" {
			continue
		}
		n, ok := pyInt(it)
		if !ok {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// orderedKeys — ключи вложенного объекта в порядке файла (nil — не объект).
func orderedKeys(raw json.RawMessage) []string {
	if raw == nil {
		return nil
	}
	keys, _, err := decodeObject(raw)
	if err != nil {
		return nil
	}
	return keys
}

func cardVar(name string) bool {
	for _, v := range cardVars {
		if strings.EqualFold(v, name) {
			return true
		}
	}
	return false
}

// topology — первый отказ «одна карта, одна последовательность» (§6.3) по итоговому списку и ключам run-конфига.
func topology(rc *RunConfig, final []string) *Refusal {
	gpus, ok := gpuList(rc.raw["gpu"])
	if !ok || len(gpus) > 1 {
		return topoRefusal("gpu")
	}
	for _, k := range []string{"gpu_roles", "gpu_none", "split_serve", "split_engine_note"} {
		if _, has := rc.raw[k]; has {
			return topoRefusal(k)
		}
	}
	if raw, has := rc.raw["replicas"]; has && !replicasOne(raw) {
		return topoRefusal("replicas")
	}
	for _, k := range orderedKeys(rc.raw["env"]) {
		if cardVar(k) {
			return topoRefusal("env." + k)
		}
	}
	if r := visionCard(rc, gpus); r != nil {
		return r
	}
	for _, a := range final {
		if name := flagName(a); isOneOf(name, multiCardFlags) {
			return topoRefusal(name)
		}
	}
	return nil
}

// replicasOne — replicas со значением null, 0 или 1 (удаляется); иначе — отказ.
func replicasOne(raw json.RawMessage) bool {
	v, _ := pyValue(raw)
	if v == nil {
		return true
	}
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	f, err := n.Float64()
	return err == nil && (f == 0 || f == 1)
}

// engineCard — фактический номер карты движка (§6.3, «Фактические номера карт»; child_env и hip_visible
// serve/server.py обеих установок). known == false — номер не вычисляется; key — ключ для текста отказа.
func engineCard(rc *RunConfig, gpus []int) (card string, known bool, key string) {
	backend, _ := pyValue(rc.raw["backend"])
	switch backend {
	case nil, "cuda":
		if len(gpus) == 1 {
			return strconv.Itoa(gpus[0]), true, ""
		}
		return "", false, "gpu"
	case "hip":
		if ord, has := pyValue(rc.raw["hip_ordinal"]); has && ord != nil && strings.TrimSpace(pyStr(ord)) != "" && len(gpus) <= 1 {
			if n, ok := pyInt(pyStr(ord)); ok {
				return strconv.Itoa(n), true, ""
			}
		}
		if len(gpus) == 1 {
			return strconv.Itoa(gpus[0]), true, ""
		}
		return "", false, "gpu"
	}
	return "", false, "backend"
}

// visionCard — отказ, если кодировщик картинок на видеокарте получит не ту карту, что движок (§6.3; vision_env).
func visionCard(rc *RunConfig, gpus []int) *Refusal {
	v, _ := pyValue(rc.raw["vision"])
	vision, ok := v.(map[string]any)
	if !ok || !pyTruthy(vision["gpu"]) {
		return nil
	}
	var visionRaw map[string]json.RawMessage
	_ = json.Unmarshal(rc.raw["vision"], &visionRaw)
	for _, k := range orderedKeys(visionRaw["env"]) {
		if cardVar(k) {
			return visionRefusal("vision.env." + k)
		}
	}
	dev, has := vision["cuda_device"]
	if !has || dev == nil {
		return nil // наследует окружение движка и ту же единственную видимую карту
	}
	card, known, key := engineCard(rc, gpus)
	if !known {
		return visionRefusal(key)
	}
	if pyStr(dev) != card {
		return visionRefusal("vision.cuda_device")
	}
	return nil
}

// Derive строит производный конфиг (§6.3) из run-конфига, значений хоста и переопределений модели и профиля (§6.4).
// Отказ до запуска — *Refusal; ошибка разбора переопределений или --max-context — обычная ошибка.
func Derive(rc *RunConfig, in Input) (Result, error) {
	p, err := build(rc, in.ModelArgs, in.ProfileArgs)
	if err != nil {
		return Result{}, err
	}
	if p.topo != nil {
		return Result{}, p.topo
	}
	if p.draft != nil {
		return Result{}, p.draft
	}
	set := map[string]any{
		"args": p.final, "host": "127.0.0.1", "port": in.Port, "open_browser": false, "log": in.EngineLog,
		"aliases": []string{in.Name},
	}
	order := []string{"args", "host", "port", "open_browser", "log", "aliases"}
	if p.specK > 0 {
		set["qwen4_mtp_spec"] = p.specK
		order = append(order, "qwen4_mtp_spec")
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	n := 0
	put := func(key string, raw []byte) {
		if n > 0 {
			buf.WriteByte(',')
		}
		n++
		buf.Write(marshal(key))
		buf.WriteByte(':')
		buf.Write(raw)
	}
	written := map[string]bool{}
	var dropped []string
	for _, k := range rc.keys {
		low := strings.ToLower(k)
		switch {
		case droppedKeys[low] || strings.HasPrefix(low, "before_load") || low == "replicas":
			dropped = append(dropped, k)
		case set[k] != nil:
			put(k, marshal(set[k]))
			written[k] = true
		default:
			put(k, rc.raw[k])
		}
	}
	for _, k := range order {
		if !written[k] {
			put(k, marshal(set[k]))
		}
	}
	buf.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, buf.Bytes(), "", "  "); err != nil {
		return Result{}, fmt.Errorf("derived config: %w", err)
	}
	out.WriteByte('\n')
	return Result{
		Config:        out.Bytes(),
		Args:          p.final,
		Overridden:    p.overridden,
		Dropped:       append(dropped, p.droppedFlags...),
		ContextLength: p.ctx,
		Vision:        p.vision,
	}, nil
}

// marshal — JSON без замены <, > и & на <… (пути и имена читаются человеком).
func marshal(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}
