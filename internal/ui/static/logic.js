import { lang, locale, t } from './lang.js';

const STATUSES = ['loaded', 'loading', 'unloaded', 'failed'];
const KINDS = ['model', 'mmproj', 'adapter', 'unknown'];
const ERROR_CODES = ['invalid_admin_credentials', 'host_not_allowed', 'model_in_use', 'model_is_default', 'models_not_migrated',
  'already_migrated', 'config_changed_on_disk', 'config_invalid', 'config_write_failed', 'host_paused', 'model_not_found',
  'dialog_open', 'local_session_required', 'runtime_not_recognized'];

// freshestFailed — имя модели с действующей меткой failed и самой поздней ошибкой (у неё больше всего retry_in_ms:
// срок метки у всех одинаковый); при равенстве — первое по алфавиту; нет — ''.
export function freshestFailed(failed) {
  let best = '';
  let bestMs = -1;
  for (const f of failed || []) {
    if (!(f.retry_in_ms > 0)) continue;
    if (f.retry_in_ms > bestMs || (f.retry_in_ms === bestMs && f.model < best)) {
      best = f.model;
      bestMs = f.retry_in_ms;
    }
  }
  return best;
}

export function statusLine(st) {
  let text;
  switch (st.state) {
    case 'loading':
      text = t('sLoading', st.model);
      break;
    case 'ready':
      text = t('sReady', st.model);
      if (st.inflight > 0) text += t('sAnswering', st.inflight);
      break;
    case 'draining': {
      let target = st.target;
      if (!target) target = t('sDrainUnload');
      else if (target === st.model) target = t('sDrainRestart');
      text = t('sDraining', st.model, target);
      break;
    }
    case 'stopping':
      text = t('sStopping', st.model);
      break;
    case 'wait_vram':
      text = t('sWaitVram');
      break;
    default: {
      text = t('sEmpty');
      const m = freshestFailed(st.failed);
      if (m) text = t('sFailed', m);
    }
  }
  return st.paused ? t('sPaused', text) : text;
}

export function gb(mib) {
  if (typeof mib !== 'number' || !Number.isFinite(mib)) return '';
  const n = (mib / 1024).toFixed(1);
  return t('gb', lang() === 'ru' ? n.replace('.', ',') : n);
}

export function parseArgs(text) {
  return String(text).split(/\r?\n/).map((s) => s.trim()).filter((s) => s !== '');
}

export function formatArgs(args) {
  return (args || []).join('\n');
}

export function suggestName(path, taken) {
  let base = String(path).split(/[\\/]/).pop() || '';
  base = base.replace(/\.gguf$/i, '').replace(/-\d{5}-of-\d{5}$/i, '');
  let name = base.toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/-{2,}/g, '-');
  name = name.replace(/^[^a-z0-9]+/, '').slice(0, 64).replace(/[-._]+$/, '');
  if (name === '') name = 'model';
  const used = new Set((taken || []).map((s) => String(s).toLowerCase()));
  if (!used.has(name)) return name;
  for (let n = 2; ; n++) {
    const suffix = `-${n}`;
    const candidate = name.slice(0, 64 - suffix.length).replace(/[-._]+$/, '') + suffix;
    if (!used.has(candidate)) return candidate;
  }
}

export function contextLabel(m) {
  const now = m.context_length > 0 ? String(m.context_length) : '—';
  if (m.next && m.next.context_length !== m.context_length) {
    const next = m.next.context_length > 0 ? String(m.next.context_length) : '—';
    return t('ctxAfterRestart', now, next);
  }
  return now;
}

const FIELD_RE = /^models\[(\d+)\](.*)$/;
const ARGS_RE = /^\.args(?:\[(\d+)\])?$/;
const PROFILE_RE = /^\.profiles\[(\d+)\](?:\.(name|args)(?:\[(\d+)\])?)?$/;
const VARIANT_RE = /^\.variants\[(\d+)\](?:\.(?:name|logit_bias_file))?$/;

// parseField — поле ошибки 422 после PUT (§9.5): {model, part, profile, arg}; part — 'model', 'id', 'runtime', 'path',
// 'args', 'profiles', 'profile-name', 'profile-args' или 'variant' (номер варианта — в profile); нет индекса — -1. Другие
// поля (например, ошибки файла) — null.
export function parseField(field) {
  const m = FIELD_RE.exec(String(field));
  if (!m) return null;
  const model = Number(m[1]);
  const rest = m[2];
  if (rest === '') return { model, part: 'model', profile: -1, arg: -1 };
  if (rest === '.id' || rest === '.path' || rest === '.profiles' || rest === '.runtime') {
    return { model, part: rest.slice(1), profile: -1, arg: -1 };
  }
  const v = VARIANT_RE.exec(rest);
  if (v) return { model, part: 'variant', profile: Number(v[1]), arg: -1 };
  let a = ARGS_RE.exec(rest);
  if (a) return { model, part: 'args', profile: -1, arg: a[1] === undefined ? -1 : Number(a[1]) };
  a = PROFILE_RE.exec(rest);
  if (a) {
    return { model, part: a[2] === 'args' ? 'profile-args' : 'profile-name', profile: Number(a[1]),
      arg: a[3] === undefined ? -1 : Number(a[3]) };
  }
  return null;
}

// docVariants — варианты модели вида для тела PUT: только name и logit_bias_file, в том же порядке (прочие поля вида —
// entries, hand_only, problem — строгий разбор тела отверг бы); нет вариантов — [].
export function docVariants(m) {
  return (m.variants || []).map((v) => ({ name: v.name, logit_bias_file: v.logit_bias_file }));
}

// docFromView — документ PUT из вида GET /api/admin/models: id, runtime (если он есть в виде), path, args, профили и
// варианты (только у модели с непустым списком) моделей в том же порядке; списки — копии. Раздела runtimes в документе
// нет: хост берёт его из опорного (§10.3 v3).
export function docFromView(view) {
  return {
    models: (view.models || []).map((m) => {
      const d = { id: m.id };
      if (m.runtime) d.runtime = m.runtime;
      d.path = m.path;
      d.args = [...(m.args || [])];
      d.profiles = (m.profiles || []).map((p) => ({ name: p.name, args: [...(p.args || [])] }));
      const variants = docVariants(m);
      if (variants.length > 0) d.variants = variants;
      return d;
    }),
  };
}

export function modelForSave(orig, fields) {
  const m = { id: fields.id };
  const runtime = fields.runtime !== undefined ? fields.runtime : orig && orig.runtime;
  if (runtime) m.runtime = runtime;
  Object.assign(m, { path: fields.path, args: fields.args, profiles: fields.profiles });
  const variants = docVariants(fields.variants !== undefined ? fields : orig || {});
  if (variants.length > 0) m.variants = variants;
  return m;
}

export function docWithModel(doc, index, m) {
  const models = [...doc.models];
  models[index] = m;
  return { models };
}

export function newModelRuntime(view) {
  const llama = (view.runtimes || []).filter((r) => r.kind === 'llama');
  return llama.length === 1 ? llama[0].id : undefined;
}

export function projectorOf(args) {
  let value = '';
  for (let i = 0; i < args.length; i++) {
    if ((args[i] === '--mmproj' || args[i] === '-mm') && i + 1 < args.length) value = args[i + 1];
  }
  return value;
}

export function setProjector(args, path) {
  const out = [];
  for (let i = 0; i < args.length; i++) {
    if (args[i] === '--mmproj' || args[i] === '-mm') {
      i++;
      continue;
    }
    out.push(args[i]);
  }
  if (path) out.push('--mmproj', path);
  return out;
}

export function statusText(status) {
  return STATUSES.includes(status) ? t(`st_${status}`) : String(status);
}

export function kindText(kind) {
  return KINDS.includes(kind) ? t(`kind_${kind}`) : String(kind);
}

export function errorText(err) {
  if (!err) return '';
  if (err.status === 429 || err.code === 'too_many_attempts') return t('tooMany');
  if (err.status === 0) return t('noConnection');
  const known = ERROR_CODES.includes(err.code) ? t(`err_${err.code}`) : '';
  if (known) return err.message ? `${known} (${err.message})` : known;
  if (err.message) return `${err.message} (${err.code || err.status})`;
  return t('errorN', err.status);
}

// rowsKey — отпечаток таблицы моделей без обратного отсчёта retry_in_ms: таблица перерисовывается, только когда он
// меняется (иначе кнопки пересоздаются каждую секунду и щелчок может пропасть).
export function rowsKey(st) {
  const models = (st.models || []).map((m) => [m.id, m.base, m.profile, m.variant || '', m.runtime || '', m.status, m.context_length,
    m.default, m.failed ? [m.failed.exit_code, m.failed.message] : null, m.next ? m.next.context_length : null]);
  return JSON.stringify([Boolean(st.paused), st.config ? st.config.mode : '', unavailableRuntimes(st), models]);
}

export function canForceUnload(st) {
  return st.state === 'ready' || st.state === 'draining';
}

export function forceConfirmText(inflight) {
  return inflight > 0 ? t('confirmForce', inflight) : t('confirmUnloadIdle');
}

// brokenFileConfirmText — вопрос перед записью, если models.yaml на диске с ошибками (вид несёт disk_errors);
// исправный файл — ''.
export function brokenFileConfirmText(view) {
  return view && Array.isArray(view.disk_errors) && view.disk_errors.length > 0
    ? t('brokenFile')
    : '';
}

export function savedText(res, verb) {
  let text = verb;
  if (res.restart_required && res.restart_required.length > 0) text += t('needRestart', res.restart_required.join(', '));
  if (res.warnings && res.warnings.length > 0) text += t('warningsN', res.warnings.length);
  return text;
}

export function localTime(iso) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleString(locale());
}

function underRoot(root, path) {
  if (root.startsWith('/')) return path.startsWith(root.replace(/\/+$/, '') + '/');
  const r = root.replace(/\\+$/, '').toLowerCase();
  return r !== '' && path.toLowerCase().startsWith(`${r}\\`);
}

// groupByRoot — файлы поиска по каталогам (§10.2 п. 5): [{root, files}] в порядке roots; файл — в первом каталоге, внутри
// которого лежит (на Windows без учёта регистра); остальные — в группе root ''.
export function groupByRoot(roots, files) {
  const groups = roots.map((root) => ({ root, files: [] }));
  const rest = { root: '', files: [] };
  for (const f of files) {
    const g = groups.find((x) => underRoot(x.root, f.path));
    (g || rest).files.push(f);
  }
  if (rest.files.length > 0) groups.push(rest);
  return groups;
}

export function relPath(root, path) {
  if (!underRoot(root, path)) return path;
  return path.slice(root.replace(/[\\/]+$/, '').length + 1);
}

// ——— v3: адрес, рантаймы, Strata, журнал движка (F8) ———

const GO_TARGETS = ['runtimes', 'add-runtime'];

export function parseFragment(hash) {
  const p = new URLSearchParams(String(hash || '').replace(/^#/, ''));
  const go = p.get('go') || '';
  return { otp: p.get('otp') || '', lang: p.get('lang') || '', go: GO_TARGETS.includes(go) ? go : '' };
}

// takeAddress — код (#otp= или ?otp=) и переход go из адреса loc; затем адрес очищается через hist.replaceState
// (§12.2: go читается до очистки). Пустой адрес не трогается.
export function takeAddress(loc, hist) {
  const f = parseFragment(loc.hash);
  const query = new URLSearchParams(loc.search || '');
  const otp = f.otp || query.get('otp') || '';
  if (String(loc.hash || '').replace(/^#/, '') !== '' || query.has('otp')) hist.replaceState(null, '', loc.pathname);
  return { otp, go: f.go };
}

export function runtimesReadOnly(view) {
  return !view || view.local !== true;
}

export const BROWSE_VISIBLE = true;

export function browseVisible(view) {
  return BROWSE_VISIBLE && !runtimesReadOnly(view);
}

export function runtimeActions(view) {
  return runtimesReadOnly(view) ? ['find'] : ['edit', 'delete', 'find'];
}

export function applyFileVisible(st) {
  return Boolean(st && st.config && st.config.mode === 'file');
}

export function unavailableRuntimes(st) {
  return ((st && st.runtimes) || []).filter((r) => r.available === false).map((r) => r.id);
}

// runtimeDocDirs — models_dirs рантайма вида для документа. У Strata без списка в файле вид подставляет вычисленный
// корень — папку рантайма (§5.3); такой список [dir] в файл не пишется, иначе смена dir оставила бы поиск в прежней
// папке. Явный список из одной папки рантайма неотличим от вычисленного и записывается так же пустым — смысл тот же.
export function runtimeDocDirs(r) {
  const dirs = (r && r.models_dirs) || [];
  if (r.kind === 'strata' && dirs.length === 1 && dirs[0] === r.dir) return [];
  return [...dirs];
}

function docRuntime(r) {
  return { id: r.id, kind: r.kind, dir: r.dir, exe: r.exe || '', models_dirs: runtimeDocDirs(r),
    default_args: r.default_args == null ? null : [...r.default_args] };
}

export function docRuntimes(view) {
  return ((view && view.runtimes) || []).map(docRuntime);
}

// runtimeForSave — рантайм формы для тела PUT: id, вид, папка и папки моделей из fields; exe — прежний только у llama
// (новый рантайм и смена вида на Strata — '': exe бывает только у llama); общие флаги — только у llama (пустое поле
// при прежнем null — null).
export function runtimeForSave(orig, fields) {
  let def = null;
  if (fields.kind === 'llama' && (fields.defaultArgs.length > 0 || (orig && orig.default_args != null))) def = [...fields.defaultArgs];
  const exe = orig && fields.kind === 'llama' ? orig.exe || '' : '';
  return { id: fields.id, kind: fields.kind, dir: fields.dir, exe, models_dirs: [...fields.modelsDirs], default_args: def };
}

// docPath — путь из файловой системы («Обзор», выбор из поиска) для поля с синтаксисом %VAR%: «%» удваивается, хост
// раскрывает %% обратно в «%» (§5.1).
export function docPath(path) {
  return String(path).replaceAll('%', '%%');
}

// fsPath — обратное docPath для начальной папки системного диалога («Обзор», Q22): %% → %; одиночные % (%VAR%)
// остаются как записаны.
export function fsPath(value) {
  return String(value).replaceAll('%%', '%');
}

export function docWithRuntimes(view, index, rt) {
  const runtimes = docRuntimes(view);
  if (rt) runtimes[index] = rt;
  else runtimes.splice(index, 1);
  return { runtimes, models: docFromView(view).models };
}

export const PV12_FLAGS = ['--max-context', '--kv', '--kv-resident', '--prefill', '--spec', '--spec-min-p', '--vram-reserve-mib',
  '--expert-cache'];
const PV12_VALUE = /^[A-Za-z0-9._-]{1,32}$/;

function groupsOf(args) {
  const out = [];
  for (let start = 0; start < args.length;) {
    let end = start + 1;
    while (end < args.length && !args[end].startsWith('--')) end++;
    out.push([start, end]);
    start = end;
  }
  return out;
}

// strataArgIssues — индексы аргументов, которые хост отвергнет по PV12 (как checkStrataArgs в internal/config):
// флаг вне списка или без значения по правилу — индекс флага; лишние значения — их индексы.
export function strataArgIssues(args) {
  const out = [];
  for (const [start, end] of groupsOf(args)) {
    if (!PV12_FLAGS.includes(args[start]) || end - start < 2 || !PV12_VALUE.test(args[start + 1])) out.push(start);
    else for (let k = start + 2; k < end; k++) out.push(k);
  }
  return out;
}

// strataProfileIssues — номера профилей модели Strata, чьи args изменены относительно orig (профиль ищется по имени)
// и не проходят PV12 (§11 п. 4); неизменённый профиль не проверяется.
export function strataProfileIssues(orig, m) {
  const before = new Map(((orig && orig.profiles) || []).map((p) => [p.name, JSON.stringify(p.args)]));
  const out = [];
  (m.profiles || []).forEach((p, i) => {
    if (before.get(p.name) !== JSON.stringify(p.args) && strataArgIssues(p.args).length > 0) out.push(i);
  });
  return out;
}

export function contextOf(args) {
  let v = '';
  for (const [start, end] of groupsOf(args)) if (args[start] === '--max-context' && end - start > 1) v = args[start + 1];
  return v;
}

export function setContext(args, value) {
  const rest = [];
  for (const [start, end] of groupsOf(args)) if (args[start] !== '--max-context') rest.push(...args.slice(start, end));
  const v = String(value || '').trim();
  return v ? ['--max-context', v, ...rest] : rest;
}

export function beginLog(ui, id, els) {
  ui.logModel = id;
  els.text.textContent = '';
  els.engine.textContent = '';
}

export function applyLog(ui, id, resp, els) {
  if (id !== ui.logModel) return false;
  els.text.textContent = resp.text || '';
  els.engine.textContent = resp.engineLog || '';
  return true;
}

export function failLog(ui, id, els) {
  if (id === ui.logModel) els.engine.textContent = '';
}

// ——— настройки клиентов (§10.8 v3): тексты из ответа GET /api/admin/client-settings и полей экрана «Клиенты» ———

export const CLIENT_FILES = { opencode: 'locallm-opencode.json', pi: 'locallm-pi-auth.json' };

export function clientBase(addr) {
  return String(addr || '').trim().replace(/\/+$/, '').replace(/\/v1$/i, '').replace(/\/+$/, '');
}

export function providerNameOk(name) {
  return /^[A-Za-z0-9_-]{1,64}$/.test(String(name || ''));
}

export function modelIdOk(id) {
  return /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(String(id || ''));
}

// ocJSON — JSON.stringify для opencode: `{` внутри строк пишется как \u007b. opencode 2.x подставляет {file:…} и
// {env:…} в сыром тексте до разбора JSON; после разбора значение то же.
function ocJSON(v) {
  return JSON.stringify(v, null, 2).replace(/"(?:[^"\\]|\\.)*"/g, (str) => str.replace(/\{/g, '\\u007b'));
}

function opencodeProvider(cs, addr, name) {
  if (!providerNameOk(name)) return null;
  const models = {};
  for (const m of cs.models || []) {
    const item = { modelID: m.id, name: m.id,
      capabilities: { tools: true, input: m.input_modalities || ['text'], output: ['text'] } };
    if (m.context_length > 0) item.limit = { context: m.context_length, output: Math.min(32768, m.context_length) };
    models[m.id] = item;
  }
  return { name: 'locallm', package: '@opencode/ai/providers/openai-compatible',
    settings: { baseURL: `${clientBase(addr)}/v1`, apiKey: cs.key }, models };
}

export function opencodeText(cs, addr, name) {
  const p = opencodeProvider(cs, addr, name);
  return p ? `${ocJSON({ $schema: 'https://opencode.ai/config.json', providers: { [name]: p } })}\n` : '';
}

export function opencodeBlock(cs, addr, name) {
  const p = opencodeProvider(cs, addr, name);
  return p ? `${JSON.stringify(name)}: ${ocJSON(p)}` : '';
}

// piKey — ключ для auth.json pi: `$` → `$$`, ведущий `!` → `$!` (иначе pi подставит переменную или выполнит команду).
export function piKey(key) {
  const k = String(key || '').replace(/\$/g, '$$$$');
  return k.startsWith('!') ? `$${k}` : k;
}

export function piText(cs, addr) {
  const entry = { type: 'api_key', key: piKey(cs.key), env: { LLAMA_BASE_URL: clientBase(addr) } };
  return `${JSON.stringify({ 'llama.cpp': entry }, null, 2)}\n`;
}

export function piEntry(cs, addr) {
  return `"llama.cpp": ${JSON.stringify(JSON.parse(piText(cs, addr))['llama.cpp'], null, 2)}`;
}

export const CLIENT_OSES = ['macos', 'linux', 'windows'];

export function clientOS(ua) {
  if (/windows/i.test(ua || '')) return 'windows';
  if (/mac|iphone|ipad/i.test(ua || '')) return 'macos';
  return 'linux';
}

export function clientPaths(os) {
  const j = (...p) => (os === 'windows' ? `%USERPROFILE%\\${p.join('\\')}` : `~/${p.join('/')}`);
  return { ocDir: j('.config', 'opencode'), ocFile: j('.config', 'opencode', 'opencode.json'),
    piAuth: j('.pi', 'agent', 'auth.json'), piSettings: j('.pi', 'agent', 'settings.json') };
}

// clientGuide — шаги инструкции (§10.8) как [ключ i18n, ...подстановки] для opencode и pi, строка модели по умолчанию
// и проверочные команды. Команда — только при верных имени провайдера и модели, иначе ''. /login pi (clPi3) — только
// когда piKey(key) не меняет ключ: pi проверяет введённый ключ запросом к хосту как есть; иначе пояснение clPi3No.
export function clientGuide(os, name, model, key) {
  const p = clientPaths(os);
  const pi = [['clPi1', p.piAuth]];
  if (os !== 'windows') pi.push(['clPiChmod', `chmod 600 ${p.piAuth}`]);
  pi.push(['clPi2'], [piKey(key) === String(key || '') ? 'clPi3' : 'clPi3No'], ['clPi4', p.piSettings], ['clPi5']);
  const modelOk = modelIdOk(model);
  return {
    opencode: [['clOc1', p.ocDir, p.ocFile], ['clOc2', name], ['clOc3'], ['clOc4'], ['clOcOld']],
    pi,
    modelLine: `"model": ${JSON.stringify(`${name}/${model}`)}`,
    ocCheck: providerNameOk(name) && modelOk ? `opencode run -m ${name}/${model} "привет"` : '',
    piCheck: modelOk ? `pi -p --provider llama.cpp --model ${model} "привет"` : '',
  };
}
