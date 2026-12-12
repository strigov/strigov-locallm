import { createApi } from './api.js';
import { LANGS, LANG_NAMES, lang, pickLang, setLang, t } from './lang.js';
import { Poller } from './poller.js';
import {
  CLIENT_FILES, CLIENT_OSES, PV12_FLAGS, applyFileVisible, clientBase, clientGuide, clientOS, opencodeBlock, opencodeText,
  piEntry, piKey, piText, providerNameOk, applyLog, beginLog, brokenFileConfirmText, browseVisible, canForceUnload, contextLabel, contextOf,
  docFromView, docWithModel, docWithRuntimes, errorText, failLog, forceConfirmText, formatArgs, gb, groupByRoot, kindText, localTime,
  modelForSave, newModelRuntime, parseArgs, runtimeDocDirs, parseField, parseFragment, projectorOf, relPath, rowsKey, runtimeActions, runtimeForSave, docPath, fsPath,
  runtimesReadOnly, savedText, setContext, setProjector, statusLine, statusText, strataArgIssues, strataProfileIssues, suggestName, takeAddress,
  unavailableRuntimes,
} from './logic.js';

const LANG_KEY = 'locallm.lang'; // выбранный язык в localStorage

let storage = null;
try {
  storage = window.sessionStorage;
} catch {
  storage = null;
}
const api = createApi((url, init) => fetch(url, init), storage);

const ui = {
  poller: null,
  viewGen: 0,
  scanGen: 0,
  scanReady: 0,
  noticeTimer: null,
  st: null, // последний ответ /api/admin/state
  rows: '', // rowsKey последней отрисованной таблицы
  banners: '',
  view: null, // вид GET /api/admin/models
  viewEtag: '',
  applied: undefined,
  disk: undefined,
  editor: null, // {index, doc, etag, vm, mmproj, runtime}
  pickForEditor: false,
  scan: null,
  scanRuntime: '', // поиск по одному рантайму ('' — все)
  logModel: '',
  go: '', // переход из адреса (§12.2): 'runtimes' или 'add-runtime'
  rtForm: null, // {index, orig, kind, dir, etag, argsText, broken, probe, suggested}
  pollFailed: false, // в сообщении — ошибка опроса: снять при следующем ответе
  clients: null, // ответ GET /api/admin/client-settings (ключ клиента: только в памяти вкладки)
  clientsGen: 0, // номер запроса настроек клиентов: выход и потеря авторизации его меняют — поздний ответ отбрасывается
};
const lockedArgs = new WeakMap(); // строка профиля hand_only → её аргументы без изменений
let profileSeq = 0; // номера id полей профилей: подписи связаны с полями

const el = (id) => document.getElementById(id);
const logEls = () => ({ text: el('log-text'), engine: el('log-engine') });

function make(tag, text, cls) {
  const node = document.createElement(tag);
  if (text !== undefined && text !== null) node.textContent = String(text);
  if (cls) node.className = cls;
  return node;
}

function button(text, onClick, cls) {
  const b = make('button', text, cls);
  b.type = 'button';
  b.addEventListener('click', onClick);
  return b;
}

// say — текст ключа key на текущем языке; ключ и подстановки запоминаются в data-i18n, и translatePage переводит
// узел при смене языка. key '' — пустой текст без перевода.
function say(node, key, ...args) {
  if (!key) {
    delete node.dataset.i18n;
    delete node.dataset.i18nArgs;
    node.textContent = '';
    return node;
  }
  node.dataset.i18n = key;
  if (args.length > 0) node.dataset.i18nArgs = JSON.stringify(args);
  else delete node.dataset.i18nArgs;
  node.textContent = t(key, ...args);
  return node;
}

function raw(node, text) {
  delete node.dataset.i18n;
  delete node.dataset.i18nArgs;
  node.textContent = text || '';
}

function translatePage() {
  for (const n of document.querySelectorAll('[data-i18n]')) {
    n.textContent = t(n.dataset.i18n, ...(n.dataset.i18nArgs ? JSON.parse(n.dataset.i18nArgs) : []));
  }
  el('search').placeholder = t('search');
  el('search').setAttribute('aria-label', t('search'));
  document.documentElement.lang = lang();
}

function storedLang() {
  try {
    return window.localStorage.getItem(LANG_KEY) || '';
  } catch {
    return '';
  }
}

function storeLang(code) {
  try {
    window.localStorage.setItem(LANG_KEY, code);
  } catch {
    // хранилище недоступно: язык действует до закрытия вкладки
  }
}

function initLang() {
  const fromTray = pickLang([parseFragment(window.location.hash).lang]);
  if (fromTray) storeLang(fromTray);
  setLang(fromTray || pickLang([storedLang()]) || pickLang(navigator.languages || [navigator.language]) || 'ru');
}

function chooseLang(code) {
  setLang(code);
  storeLang(lang());
  el('lang').value = lang();
  translatePage();
  if (ui.st) {
    ui.rows = '';
    ui.banners = '';
    applyState(ui.st, true);
  }
  if (ui.scan && !el('scan').hidden && ui.scanGen === ui.scanReady) renderScan();
  if (ui.editor) fillProjectors();
  if (ui.view) renderRuntimes(ui.view);
}

function show(id, on) {
  el(id).hidden = !on;
}

function lampOf(st) {
  if (st.paused) return 'blue';
  if (st.state === 'empty') return 'gray';
  if (st.state === 'ready') return 'green';
  return 'yellow';
}

function setMessage(text, isError) {
  ui.pollFailed = false;
  show('notice', Boolean(text));
  clearTimeout(ui.noticeTimer);
  if (text && !isError) ui.noticeTimer = window.setTimeout?.(() => setMessage(''), 6500);
  const m = el('message');
  m.textContent = text || '';
  m.classList.toggle('error', Boolean(isError));
}

function stopPoller() {
  if (ui.poller) {
    ui.poller.stop();
    ui.poller = null;
  }
}

// ——— вход ———

function showLogin(key, text) {
  stopPoller();
  clearClients();
  ui.viewGen++;
  ui.scanGen++;
  ui.st = ui.view = ui.scan = null;
  ui.logModel = '';
  show('logout-btn', false);
  el('version').textContent = '';
  closeEditor();
  closeRuntimeForm();
  show('scan', false);
  show('log', false);
  show('main', false);
  show('login', true);
  if (key) say(el('login-error'), key);
  else raw(el('login-error'), text);
  el('admin-key').focus();
}

async function onLogin() {
  if (el('login-btn').disabled) return;
  const key = el('admin-key').value.trim();
  if (key === '') {
    say(el('login-error'), 'enterKey');
    return;
  }
  el('login-btn').disabled = true;
  try {
    await api.login({ admin_key: key });
    el('admin-key').value = '';
    enterMain();
  } catch (err) {
    if (err.status === 401) say(el('login-error'), 'badKey');
    else raw(el('login-error'), errorText(err));
  } finally {
    el('login-btn').disabled = false;
  }
}

function enterMain() {
  stopPoller();
  show('login', false);
  show('main', true);
  show('logout-btn', true);
  for (const id of ['models-body', 'runtimes-body', 'banners', 'since-text', 'vram-text', 'inflight', 'queue', 'count']) el(id).replaceChildren();
  for (const id of ['filters', 'models-empty', 'no-match', 'rt-add']) show(id, false);
  for (const id of ['pause-btn', 'unload-btn', 'force-btn', 'scan-btn']) el(id).disabled = true;
  el('pause-force').checked = false;
  el('filter').value = el('search').value = '';
  raw(el('login-error'), '');
  setMessage('');
  ui.rows = '';
  ui.banners = '';
  ui.applied = undefined;
  ui.disk = undefined;
  ui.pollFailed = false;
  el('bar').dataset.lamp = '';
  el('status-text').textContent = t('gettingState');
  ui.poller = new Poller({
    fetchState: () => api.state(),
    onState: applyState,
    onError: (err) => {
      setMessage(errorText(err), true);
      ui.pollFailed = true;
    },
    onAuthLost: () => showLogin('authLost'),
    env: {
      setTimer: (fn, ms) => window.setTimeout(fn, ms),
      clearTimer: (id) => window.clearTimeout(id),
      visible: () => document.visibilityState === 'visible',
    },
  });
  ui.poller.start();
  showScreen(ui.go ? 'runtimes' : 'models');
  loadModels();
}

function showScreen(name) {
  if (name !== 'clients') clearClients();
  for (const s of ['models', 'runtimes', 'clients']) {
    el('tab-' + s).tabIndex = name === s ? 0 : -1;
    show(`screen-${s}`, name === s);
    el(`tab-${s}`).setAttribute('aria-selected', String(name === s));
  }
}

function fail(err) {
  if (err && err.status === 401) {
    if (!api.token()) showLogin('authLost');
    return;
  }
  setMessage(errorText(err), true);
}

export async function onLogout() {
  stopPoller();
  clearClients();
  show('main', false);
  show('logout-btn', false);
  try {
    await api.logout();
  } catch {
    // сессия уже закрыта или хост недоступен: токен всё равно стёрт
  }
  showLogin('');
}

function takeOtp() {
  const { otp, go } = takeAddress(window.location, window.history);
  ui.go = go;
  return otp;
}

// ——— состояние, шапка, баннеры, таблица ———

function update(id, value) {
  const n = el(id);
  if (n.textContent !== String(value)) n.textContent = value;
}

export function applyState(st, translating = false) {
  const prev = ui.st;
  ui.st = st;
  if (ui.pollFailed && !translating) setMessage('');
  const lamp = lampOf(st);
  if (el('bar').dataset.lamp !== lamp) el('bar').dataset.lamp = lamp;
  update('status-text', statusLine(st));
  update('version', st.version || '');
  update('vram-text', gb(st.vram?.usage_mib) || '—');
  update('inflight', st.inflight ?? '—');
  update('queue', (st.queue || []).reduce((n, q) => n + q.waiters, 0));
  if (!prev || !ui.rows || prev.state_since !== st.state_since) {
    const since = localTime(st.state_since);
    update('since-text', since ? t('since', since) : '');
  }
  if (!prev || !ui.rows || prev.paused !== st.paused) {
    say(el('pause-text'), st.paused ? 'resume' : 'pause');
    el('pause-btn').disabled = false;
    if (st.paused) el('pause-force').checked = false;
    show('pause-force-label', !st.paused);
  }
  for (const [id, off] of [['unload-btn', !st.model && !st.target], ['force-btn', !canForceUnload(st)], ['scan-btn', st.config.mode !== 'file']]) {
    if (el(id).disabled !== off) el(id).disabled = off;
  }
  renderToolbars(st);
  renderBanners();
  const key = rowsKey(st);
  if (key !== ui.rows) {
    ui.rows = key;
    renderRows(st);
  }
  const applied = st.config.applied_etag;
  const disk = st.config.disk_etag;
  if (ui.applied !== undefined && (applied !== ui.applied || disk !== ui.disk)) loadModels();
  ui.applied = applied;
  ui.disk = disk;
}

function renderBanners() {
  const st = ui.st;
  if (!st) return;
  const diskErrors = ui.view && Array.isArray(ui.view.disk_errors) ? ui.view.disk_errors : [];
  const gone = unavailableRuntimes(st);
  const key = JSON.stringify([st.config.mode, st.config.out_of_sync, st.pause_saved, diskErrors, gone]);
  if (key === ui.banners) return;
  ui.banners = key;
  const box = el('banners');
  box.replaceChildren();
  if (st.config.mode === 'legacy') {
    const b = make('div', null, 'banner');
    b.append(make('span', t('bannerLegacy')), button(t('migrate'), onMigrate));
    box.append(b);
  }
  if (st.config.out_of_sync) {
    const b = make('div', null, 'banner');
    b.append(make('span', t('bannerOutOfSync')), button(t('applyFile'), onReload));
    if (diskErrors.length > 0) {
      const list = make('ul', null, 'error');
      for (const e of diskErrors) list.append(make('li', e.field ? `${e.field}: ${e.message}` : e.message));
      b.append(list);
    }
    box.append(b);
  }
  if (gone.length > 0) {
    const b = make('div', null, 'banner');
    b.append(make('span', t('bannerRtUnavailable', gone.join(', '))), button(t('openRuntimes'), openRuntimes));
    if (applyFileVisible(st)) b.append(button(t('applyFile'), onReload));
    box.append(b);
  }
  if (st.pause_saved === false) {
    box.append(make('div', t('pauseNotSaved'), 'banner'));
  }
}

// renderToolbars — «Применить файл» на панелях инструментов «Моделей» и «Рантаймов» в режиме file, независимо от
// out_of_sync (§11 п. 10); кнопка пересоздаётся только при смене режима.
export function renderToolbars(st) {
  const mode = st.config.mode;
  for (const id of ['models-apply', 'runtimes-apply']) {
    const box = el(id);
    if (box.dataset.mode === mode) continue;
    box.dataset.mode = mode;
    box.replaceChildren(...(applyFileVisible(st) ? [say(button('', onReload), 'applyFile')] : []));
  }
}

function action(key, handler, cls = 'icon') {
  const b = button(t(key), handler, cls);
  const icon = el('icons').content?.querySelector('[data-name="' + key + '"]');
  if (icon) b.prepend(icon.cloneNode(true));
  b.title = t(key);
  return b;
}

// Фильтрация меняет только видимость. Обработчики остаются у своих моделей.
export function filterRows(st = ui.st) {
  if (!st) return;
  const q = (el('search').value || '').trim().toLowerCase();
  const status = el('filter').value;
  const rows = el('models-body').children;
  let found = 0;
  st.models.forEach((m, i) => {
    const match = (!status || status === m.status) && (!q || (m.id + ' ' + (m.runtime || '')).toLowerCase().includes(q));
    if (rows[i].hidden !== !match) rows[i].hidden = !match;
    if (match) found++;
  });
  const total = st.models.length;
  update('count', found === total ? total : found + ' / ' + total);
  show('filters', total > 0);
  show('reset', q || status);
  show('no-match', !found && total > 0);
  el('models-body').closest('.scroll').hidden = !found;
}

export function renderRows(st) {
  const body = el('models-body');
  body.replaceChildren();
  const editable = st.config.mode === 'file';
  const gone = new Set(unavailableRuntimes(st));
  for (const m of st.models) {
    const down = Boolean(m.runtime) && gone.has(m.runtime);
    const tr = make('tr', null, m.status === 'loaded' ? 'active' : '');
    const context = make('td', contextLabel(m));
    context.setAttribute('data-label', t('colContext'));
    tr.append(make('td', m.id, 'mono'), make('td', statusText(m.status), `st st-${m.status}`), context);
    const labels = make('td');
    if (m.runtime) labels.append(make('span', t('tagRuntime', m.runtime), 'tag'));
    if (down) labels.append(make('span', t('tagRtUnavailable'), 'tag bad'));
    if (m.default) labels.append(make('span', t('tagDefault'), 'tag'));
    if (m.next) labels.append(make('span', t('tagRestart'), 'tag warn'));
    if (m.failed) labels.append(make('span', t('tagFailed', m.failed.message), 'tag bad'));
    tr.append(labels);
    const acts = make('td', null, 'acts');
    // §11 п. 6: вариант — вид запроса к уже загруженной модели, без кнопок загрузки, выгрузки и перезапуска
    if (!m.variant && (m.status === 'loaded' || m.status === 'loading')) {
      acts.append(action('unload', () => command('unload', { model: m.id, force: false }, t('unloadStarted', m.id)), 'stop'));
    } else if (!m.variant) {
      const load = action('load', () => command('load', { model: m.id }, t('loadStarted', m.id)), 'load');
      load.disabled = st.paused || down;
      acts.append(load);
    }
    if (m.status === 'loaded' && !m.variant) {
      acts.append(action('restart', () => command('restart', { model: m.id }, t('restartStarted', m.id))));
    }
    acts.append(action('log', () => openLog(m.id)));
    if (editable && m.profile === '' && !m.variant) {
      acts.append(action('edit', () => editModel(m.base)), action('delete', () => onDelete(m.base), 'icon danger'));
    }
    for (const b of acts.children) b.setAttribute('aria-label', `${b.textContent}: ${m.id}`);
    tr.append(acts);
    body.append(tr);
  }
  // F3-D2 основы: недоступный сетевой models_file выглядит отсутствующим и даёт пустой каталог — показываем путь
  el('models-file').textContent = st.config.models_file || '';
  show('models-empty', st.models.length === 0);
  filterRows(st);
}

// ——— команды ———

async function command(name, body, done) {
  try {
    const r = await api.command(name, body);
    setMessage(done || '');
    return r;
  } catch (err) {
    fail(err);
    return null;
  }
}

function onPause() {
  if (!ui.st) return;
  if (ui.st.paused) {
    command('resume', {}, t('resumed'));
    return;
  }
  const force = el('pause-force').checked;
  command('pause', { force }, force ? t('pausedForce') : t('pausedSoft'));
}

function onForce() {
  const inflight = ui.st ? ui.st.inflight : 0;
  if (!window.confirm(forceConfirmText(inflight))) return;
  command('unload', { force: true }, t('forced'));
}

// ——— модели: вид, перенос, «Применить файл» ———

export async function loadModels() {
  const gen = ++ui.viewGen;
  try {
    const { data, etag } = await api.models();
    if (gen !== ui.viewGen) return;
    ui.view = data;
    ui.viewEtag = etag;
    renderBanners();
    renderRuntimes(data);
    if (ui.go === 'add-runtime' && !runtimesReadOnly(data)) startRuntimeForm(-1);
    ui.go = '';
  } catch (err) {
    if (gen === ui.viewGen) fail(err);
  }
}

function detailsText(err) {
  const d = err.detail && Array.isArray(err.detail.details) ? err.detail.details : [];
  if (d.length === 0) return errorText(err);
  return d.map((e) => (e.field ? `${e.field}: ${e.message}` : e.message)).join('; ');
}

async function onMigrate() {
  if (!window.confirm(t('confirmMigrate'))) return;
  try {
    const r = await api.migrate();
    setMessage(t('migrated', r.models_file, r.backup));
    await loadModels();
  } catch (err) {
    fail(err);
  }
}

async function onReload() {
  try {
    const { data } = await api.reload();
    setMessage(savedText(data, t('fileApplied')));
    await loadModels();
  } catch (err) {
    if (err.status === 422) {
      setMessage(t('yamlErrors', detailsText(err)), true);
      return;
    }
    fail(err);
  }
}

// ——— редактор ———

function takenIds(exceptIndex) {
  const out = [];
  const models = ui.view ? ui.view.models : [];
  models.forEach((m, i) => {
    if (i === exceptIndex) return;
    for (const base of [m.id, ...(m.profiles || []).map((p) => `${m.id}-${p.name}`)]) {
      out.push(base);
      for (const v of m.variants || []) out.push(`${base}-${v.name}`);
    }
  });
  return out;
}

function editModel(id) {
  if (!ui.view) {
    loadModels();
    setMessage(t('gettingState'));
    return;
  }
  const index = ui.view.models.findIndex((m) => m.id === id);
  if (index < 0) {
    setMessage(t('modelNotFound'), true);
    loadModels();
    return;
  }
  startEditor(index, null);
}

function runtimeOf(id) {
  return (ui.view && ui.view.runtimes ? ui.view.runtimes : []).find((r) => r.id === id) || null;
}

function edKind() {
  const r = runtimeOf(el('ed-rt').value);
  return r ? r.kind : 'llama';
}

// startEditor — редактор модели index вида; -1 — новая модель, preset — {id, path, mmproj, runtime, context, info} из
// поиска.
export function startEditor(index, preset) {
  if (!ui.view || ui.view.mode !== 'file') {
    setMessage(t('migrateFirst'), true);
    return;
  }
  const doc = docFromView(ui.view);
  const vm = index >= 0 ? ui.view.models[index] : null;
  const m = index >= 0 ? doc.models[index]
    : { id: preset ? preset.id : '', path: preset ? preset.path : '', args: [], profiles: [], variants: [] };
  if (index < 0 && preset && preset.context) m.args = setContext([], String(preset.context));
  ui.editor = {
    index, doc, etag: ui.viewEtag, vm, mmproj: preset ? preset.mmproj || [] : [], brokenConfirm: brokenFileConfirmText(ui.view),
    // рантайм модели переносится; новой — из поиска или единственный llama
    runtime: index >= 0 ? m.runtime : (preset && preset.runtime) || newModelRuntime(ui.view),
    info: vm && vm.info && vm.info.kind === 'strata' ? vm.info : (preset && preset.info) || null,
  };
  const sel = el('ed-rt');
  sel.replaceChildren();
  if (!ui.editor.runtime || !runtimeOf(ui.editor.runtime)) {
    const none = say(make('option'), 'pickRuntime');
    none.value = ui.editor.runtime || '';
    sel.append(none);
  }
  for (const r of ui.view.runtimes || []) {
    const o = make('option', `${r.id} · ${t(`kind_${r.kind}`)}`);
    o.value = r.id;
    sel.append(o);
  }
  sel.value = ui.editor.runtime || '';
  el('ed-profiles').replaceChildren();
  el('ed-variants').replaceChildren();
  clearFieldErrors();
  if (index >= 0) say(el('ed-title'), 'modelTitle', m.id);
  else say(el('ed-title'), 'newModel');
  el('ed-id').value = m.id;
  const pathLocked = Boolean(vm && vm.path_hand_only);
  el('ed-path').value = m.path;
  el('ed-path').readOnly = pathLocked;
  el('ed-pick').disabled = pathLocked;
  say(el('ed-path-note'), pathLocked ? 'handOnly' : '');
  const argsLocked = Boolean(vm && vm.args_hand_only);
  const strata = edKind() === 'strata';
  el('ed-args').value = formatArgs(strata ? setContext(m.args, '') : m.args);
  el('ed-ctx').value = strata ? contextOf(m.args) : '';
  el('ed-args').readOnly = argsLocked;
  el('ed-ctx').readOnly = argsLocked;
  say(el('ed-args-note'), argsLocked ? 'handOnly' : '');
  const reasons = vm && vm.hand_only_reasons ? vm.hand_only_reasons : [];
  if (reasons.length > 0) say(el('ed-reasons'), 'handOnlyReasons', reasons.join(', '));
  else say(el('ed-reasons'), '');
  m.profiles.forEach((p, j) => addProfileRow(p, Boolean(vm && vm.profiles[j] && vm.profiles[j].hand_only)));
  (m.variants || []).forEach((v, j) => addVariantRow(v, vm && vm.variants ? vm.variants[j] : null));
  applyKind();
  const warns = el('ed-warnings');
  warns.replaceChildren();
  for (const w of vm && vm.warnings ? vm.warnings : []) warns.append(make('li', w.field ? `${w.field}: ${w.message}` : w.message));
  fillProjectors();
  show('scan', false);
  show('editor', true);
  el('ed-id').focus();
}

function closeEditor() {
  ui.editor = null;
  ui.pickForEditor = false;
  show('editor', false);
}

// applyKind — поля редактора по виду выбранного рантайма (§11 п. 4): у strata — run-конфиг, сведения, «Контекст» и
// переопределения флагов с разрешённым списком; у llama — файл, проектор и общие флаги этого рантайма.
function applyKind() {
  const ed = ui.editor;
  if (!ed) return;
  const strata = edKind() === 'strata';
  say(el('ed-path-label'), strata ? 'edRunConfig' : 'colFile');
  say(el('ed-args-label'), strata ? 'edOverrides' : 'edArgs');
  if (strata) say(el('ed-args-hint'), 'edOverridesHint', PV12_FLAGS.join(' '));
  else say(el('ed-args-hint'), '');
  for (const h of el('ed-profiles').querySelectorAll('.p-hint')) profileHint(h);
  show('ed-ctx-row', strata);
  show('ed-defaults-box', !strata);
  const info = ed.info;
  if (strata && info) say(el('ed-strata-info'), 'edStrataInfo', info.model_name || '—', info.context || '—', t(info.vision ? 'yes' : 'no'));
  else say(el('ed-strata-info'), '');
  const r = runtimeOf(el('ed-rt').value);
  const effective = r
    ? (r.default_args != null ? r.default_args : ui.view.builtin_default_args)
    : ui.view.default_args;
  const defaults = formatArgs(effective);
  if (defaults) raw(el('ed-defaults'), defaults);
  else say(el('ed-defaults'), 'none');
  fillProjectors();
}

export function onRuntimeChange() {
  if (!ui.editor) return;
  if (edKind() === 'strata' && !el('ed-args').readOnly) {
    const args = parseArgs(el('ed-args').value);
    const ctx = contextOf(args);
    if (ctx) el('ed-ctx').value = ctx;
    el('ed-args').value = formatArgs(setContext(args, ''));
  }
  ui.editor.info = null;
  applyKind();
}

// addVariantRow — строка варианта (§11 п. 5): имя и файл списка; vv — вариант вида (число записей, hand_only).
function addVariantRow(v, vv) {
  const row = make('div', null, 'profile variant');
  const name = make('input', null, 'v-name');
  name.type = 'text';
  name.spellcheck = false;
  name.value = v.name;
  const file = make('input', null, 'v-file');
  file.type = 'text';
  file.spellcheck = false;
  file.value = v.logit_bias_file;
  file.readOnly = Boolean(vv && vv.hand_only);
  profileSeq += 1;
  name.id = `v-name-${profileSeq}`;
  file.id = `v-file-${profileSeq}`;
  const nameLabel = say(make('label'), 'varName');
  nameLabel.htmlFor = name.id;
  const fileLabel = say(make('label'), 'varFile');
  fileLabel.htmlFor = file.id;
  const note = make('p', null, 'note');
  if (vv && vv.entries !== null && vv.entries !== undefined) say(note, 'varEntries', vv.entries);
  else if (vv && vv.problem) raw(note, vv.problem);
  if (vv && vv.hand_only) note.textContent += ` · ${t('handOnly')}`;
  row.append(nameLabel, name, fileLabel, file, note, say(button('', () => row.remove()), 'deleteVariant'), make('p', '', 'error p-err'));
  el('ed-variants').append(row);
}

function addProfileRow(p, locked) {
  const row = make('div', null, 'profile');
  const name = make('input', null, 'p-name');
  name.type = 'text';
  name.spellcheck = false;
  name.value = p.name;
  const args = make('textarea', null, 'p-args');
  args.rows = 3;
  args.spellcheck = false;
  args.value = formatArgs(p.args);
  args.readOnly = locked;
  if (locked) lockedArgs.set(row, [...p.args]);
  profileSeq += 1;
  name.id = `p-name-${profileSeq}`;
  args.id = `p-args-${profileSeq}`;
  const nameLabel = say(make('label'), 'profileName');
  nameLabel.htmlFor = name.id;
  const argsLabel = say(make('label'), 'profileArgs');
  argsLabel.htmlFor = args.id;
  const hint = profileHint(make('p', null, 'note p-hint'));
  hint.id = `p-hint-${profileSeq}`;
  args.setAttribute('aria-describedby', hint.id);
  row.append(nameLabel, name, argsLabel, args, hint, say(make('p', null, 'note'), locked ? 'handOnly' : ''),
    say(button('', () => row.remove()), 'deleteProfile'), make('p', '', 'error p-err'));
  el('ed-profiles').append(row);
}

function profileHint(p) {
  if (ui.editor && edKind() === 'strata') return say(p, 'edOverridesHint', PV12_FLAGS.join(' '));
  return say(p, '');
}

function scanFile(path) {
  if (!ui.scan) return null;
  const p = path.trim().toLowerCase();
  return ui.scan.files.find((f) => docPath(f.path).toLowerCase() === p) || null;
}

// fillProjectors — выбор проектора из mmproj найденного файла (§10.2 п. 5) и текущего --mmproj.
function fillProjectors() {
  const ed = ui.editor;
  if (!ed) return;
  const file = scanFile(el('ed-path').value);
  // R5: проекторы найденного файла — пути файловой системы, в поле args — синтаксис документа (%%); текущий --mmproj
  // из args уже в нём и не перекодируется.
  const found = (file ? file.mmproj || [] : ed.mmproj || []).map(docPath);
  const current = projectorOf(parseArgs(el('ed-args').value));
  const options = [...new Set([...found, ...(current ? [current] : [])])];
  const sel = el('ed-proj');
  sel.replaceChildren();
  const none = make('option', t('noProjector'));
  none.value = '';
  sel.append(none);
  for (const p of options) {
    const o = make('option', p);
    o.value = p;
    sel.append(o);
  }
  sel.value = current;
  sel.disabled = el('ed-args').readOnly;
  show('ed-proj-row', options.length > 0 && edKind() !== 'strata');
}

export function onProjector() {
  el('ed-args').value = formatArgs(setProjector(parseArgs(el('ed-args').value), el('ed-proj').value));
}

function collectModel() {
  const ed = ui.editor;
  const vm = ed.vm;
  const orig = ed.index >= 0 ? ed.doc.models[ed.index] : null;
  const typed = parseArgs(el('ed-args').value);
  const fields = {
    id: el('ed-id').value.trim(),
    runtime: el('ed-rt').value || undefined,
    path: vm && vm.path_hand_only ? orig.path : el('ed-path').value.trim(),
    args: vm && vm.args_hand_only ? [...orig.args] : edKind() === 'strata' ? setContext(typed, el('ed-ctx').value) : typed,
    profiles: [],
    variants: [],
  };
  for (const row of el('ed-profiles').children) {
    const locked = lockedArgs.get(row);
    fields.profiles.push({ name: row.querySelector('.p-name').value.trim(),
      args: locked ? [...locked] : parseArgs(row.querySelector('.p-args').value) });
  }
  for (const row of el('ed-variants').children) {
    fields.variants.push({ name: row.querySelector('.v-name').value.trim(), logit_bias_file: row.querySelector('.v-file').value.trim() });
  }
  return modelForSave(orig, fields);
}

function clearFieldErrors() {
  for (const id of ['ed-id-err', 'ed-path-err', 'ed-args-err']) el(id).textContent = '';
  el('ed-errors').replaceChildren();
  for (const p of el('ed-profiles').querySelectorAll('.p-err')) p.textContent = '';
  for (const p of el('ed-variants').querySelectorAll('.p-err')) p.textContent = '';
}

// showFieldErrors — ошибки 422 у полей по details.field (§10.2 п. 4); прочие — списком под редактором.
function showFieldErrors(err, index) {
  const details = err.detail && Array.isArray(err.detail.details) ? err.detail.details : [];
  const general = el('ed-errors');
  const rows = [...el('ed-profiles').children];
  const vrows = [...el('ed-variants').children];
  let first = null; // поле первой ошибки: туда переходит фокус, чтобы ошибку было видно
  for (const d of details) {
    const f = parseField(d.field);
    let target = null;
    let input = null;
    if (f && f.model === index) {
      if (f.part === 'id') [target, input] = [el('ed-id-err'), el('ed-id')];
      else if (f.part === 'path') [target, input] = [el('ed-path-err'), el('ed-path')];
      else if (f.part === 'args') [target, input] = [el('ed-args-err'), el('ed-args')];
      else if ((f.part === 'profile-name' || f.part === 'profile-args') && rows[f.profile]) {
        target = rows[f.profile].querySelector('.p-err');
        input = rows[f.profile].querySelector(f.part === 'profile-name' ? '.p-name' : '.p-args');
      } else if (f.part === 'variant' && vrows[f.profile]) {
        target = vrows[f.profile].querySelector('.p-err');
        input = vrows[f.profile].querySelector('.v-file');
      }
    }
    if (target) target.textContent = target.textContent ? `${target.textContent}; ${d.message}` : d.message;
    else general.append(make('li', d.field ? `${d.field}: ${d.message}` : d.message));
    if (!first) first = input;
  }
  if (details.length === 0) general.append(make('li', errorText(err)));
  setMessage(t('notSaved'), true);
  if (first) first.focus();
}

export async function onSave() {
  const ed = ui.editor;
  if (!ed) return;
  if (ed.brokenConfirm && !window.confirm(ed.brokenConfirm)) return;
  clearFieldErrors();
  const m = collectModel();
  const index = ed.index >= 0 ? ed.index : ed.doc.models.length;
  const orig = ed.index >= 0 ? ed.doc.models[ed.index] : null;
  // PV12 (§5.6): у модели Strata из панели — только разрешённые флаги; изменённый список проверяется до отправки.
  if (edKind() === 'strata' && !(orig && JSON.stringify(orig.args) === JSON.stringify(m.args)) && strataArgIssues(m.args).length > 0) {
    el('ed-args-err').textContent = t('edOverridesHint', PV12_FLAGS.join(' '));
    setMessage(t('notSaved'), true);
    el('ed-args').focus();
    return;
  }
  const badProfiles = edKind() === 'strata' ? strataProfileIssues(orig, m) : [];
  if (badProfiles.length > 0) {
    const rows = el('ed-profiles').children;
    for (const i of badProfiles) rows[i].querySelector('.p-err').textContent = t('edOverridesHint', PV12_FLAGS.join(' '));
    setMessage(t('notSaved'), true);
    rows[badProfiles[0]].querySelector('.p-args').focus();
    return;
  }
  const doc = docWithModel(ed.doc, index, m); // соседние модели — из docFromView вместе с их вариантами
  el('ed-save').disabled = true;
  try {
    const { data } = await api.putModels(doc, ed.etag);
    if (ui.editor !== ed) return;
    closeEditor();
    setMessage(savedText(data, t('saved', m.id)));
    await loadModels();
  } catch (err) {
    if (ui.editor !== ed) return;
    if (err.status === 412) {
      if (window.confirm(t('fileChanged'))) {
        const id = ed.index >= 0 ? ed.doc.models[ed.index].id : '';
        await loadModels();
        const again = ui.view && id ? ui.view.models.findIndex((x) => x.id === id) : -1;
        startEditor(again, again < 0 ? { id: m.id, path: m.path, mmproj: ed.mmproj } : null);
      }
      return;
    }
    if (err.status === 422) {
      showFieldErrors(err, index);
      return;
    }
    fail(err);
  } finally {
    el('ed-save').disabled = false;
  }
}

async function onDelete(id) {
  if (!ui.view) {
    loadModels();
    setMessage(t('gettingState'));
    return;
  }
  const index = ui.view.models.findIndex((m) => m.id === id);
  if (index < 0) return;
  if (!window.confirm(t('confirmDelete', id))) return;
  const broken = brokenFileConfirmText(ui.view);
  if (broken && !window.confirm(broken)) return;
  const doc = docFromView(ui.view);
  doc.models.splice(index, 1);
  try {
    const { data } = await api.putModels(doc, ui.viewEtag);
    setMessage(savedText(data, t('deleted', id)));
    await loadModels();
  } catch (err) {
    if (err.status === 412) {
      setMessage(t('deleteRetry'), true);
      await loadModels();
      return;
    }
    if (err.status === 422) {
      setMessage(t('notDeleted', detailsText(err)), true);
      return;
    }
    fail(err);
  }
}

// ——— поиск .gguf и run-конфигов ———

export async function openScan(forEditor, runtime) {
  const gen = ++ui.scanGen;
  ui.pickForEditor = forEditor;
  ui.scanRuntime = forEditor ? el('ed-rt').value : runtime || '';
  show('scan', true);
  el('scan').scrollIntoView({ block: 'nearest' });
  el('scan-status').textContent = t('scanning');
  el('scan-list').replaceChildren();
  el('scan-errors').replaceChildren();
  try {
    const scan = await api.scan(ui.scanRuntime);
    if (gen !== ui.scanGen || el('scan').hidden) return;
    ui.scanReady = gen;
    ui.scan = scan;
    renderScan();
    el('scan').scrollIntoView({ block: 'start' });
    el('scan-close').focus();
  } catch (err) {
    if (gen !== ui.scanGen) return;
    el('scan-status').textContent = '';
    fail(err);
  }
}

function renderScan() {
  const s = ui.scan;
  // группы по рантаймам (§9 v3): у llama — файлы, у Strata — run-конфиги; ответ без групп — прежний плоский список
  const groups = Array.isArray(s.runtimes) && s.runtimes.length > 0 ? s.runtimes : [{ id: '', kind: 'llama', roots: s.roots, files: s.files, configs: [] }];
  const found = groups.reduce((n, g) => n + (g.files || []).length + (g.configs || []).length, 0);
  let status = t('scanFound', found, s.elapsed_ms);
  if (s.truncated) status += t('scanTruncated');
  if (!found && !s.roots?.length) status = t('scanNoRoots');
  el('scan-status').textContent = status;
  const list = el('scan-list');
  list.replaceChildren();
  for (const rg of groups) {
    if (rg.id) list.append(make('h3', `${rg.id} · ${t(`kind_${rg.kind}`)}`));
    if (rg.kind === 'strata') renderConfigs(list, rg);
    else renderFiles(list, rg.roots, rg.files, rg.id);
  }
  const errs = el('scan-errors');
  errs.replaceChildren();
  for (const e of s.errors) errs.append(make('li', `${e.path}: ${e.message}`));
}

function scanRow(table, tr) {
  const cols = table.children[0].children;
  for (let i = 1; i < cols.length - 1; i++) tr.children[i].setAttribute('data-label', cols[i].textContent);
  table.append(tr);
}

function renderConfigs(list, rg) {
  if (!rg.configs || rg.configs.length === 0) {
    list.append(make('p', t('noConfigs'), 'muted'));
    return;
  }
  const table = make('table');
  const head = make('tr');
  for (const h of ['colConfig', 'colModelName', 'colContext', 'colUsedBy']) head.append(make('th', t(h)));
  head.append(make('th'));
  table.append(head);
  for (const c of rg.configs) {
    const tr = make('tr');
    tr.append(make('td', c.path, 'mono'), make('td', c.model_name), make('td', c.context_length > 0 ? c.context_length : ''),
      make('td', (c.used_by || []).join(', ')));
    const act = make('td');
    act.append(button(t('pick'), () => pickConfig(rg.id, c)));
    tr.append(act);
    scanRow(table, tr);
  }
  list.append(table);
}

function pickConfig(runtime, c) {
  show('scan', false);
  const info = { kind: 'strata', model_name: c.model_name, context: c.context_length, vision: c.vision };
  if (ui.pickForEditor && ui.editor) {
    ui.pickForEditor = false;
    el('ed-path').value = docPath(c.path);
    if (c.context_length > 0 && !el('ed-ctx').readOnly) el('ed-ctx').value = String(c.context_length);
    ui.editor.info = info;
    applyKind();
    return;
  }
  ui.pickForEditor = false;
  startEditor(-1, { id: suggestName((c.model_name || c.path).replace(/\.json$/i, ''), takenIds(-1)), path: docPath(c.path), runtime,
    context: c.context_length > 0 ? c.context_length : 0, info });
}

function renderFiles(list, roots, files, runtime) {
  for (const g of groupByRoot(roots, files)) {
    list.append(make('h3', g.root || t('outsideRoots'), 'mono'));
    if (g.files.length === 0) {
      list.append(make('p', t('noGguf'), 'muted'));
      continue;
    }
    const table = make('table');
    const head = make('tr');
    for (const h of ['colFile', 'colKind', 'colArch', 'colContext', 'colSize', 'colUsedBy']) head.append(make('th', t(h)));
    head.append(make('th'));
    table.append(head);
    for (const f of g.files) {
      const tr = make('tr');
      tr.append(make('td', relPath(g.root, f.path), 'mono'), make('td', kindText(f.kind)), make('td', f.architecture),
        make('td', f.context_train > 0 ? f.context_train : ''), make('td', gb(f.size_bytes / 1048576)),
        make('td', (f.used_by || []).join(', ')));
      const act = make('td');
      if (f.kind === 'model') act.append(button(t('pick'), () => pickFile(f, runtime)));
      tr.append(act);
      scanRow(table, tr);
    }
    list.append(table);
  }
}

function pickFile(f, runtime) {
  show('scan', false);
  if (ui.pickForEditor && ui.editor) {
    ui.pickForEditor = false;
    el('ed-path').value = docPath(f.path);
    ui.editor.mmproj = f.mmproj || [];
    fillProjectors();
    return;
  }
  ui.pickForEditor = false;
  startEditor(-1, { id: suggestName(f.path, takenIds(-1)), path: docPath(f.path), mmproj: f.mmproj || [], runtime: runtime || undefined });
}

// ——— журнал модели ———

async function openLog(id) {
  beginLog(ui, id, logEls());
  show('log-engine-row', false);
  say(el('log-title'), 'logTitle', id);
  show('log', true);
  el('log-text').focus();
  await refreshLog();
}

async function refreshLog() {
  const id = ui.logModel;
  if (!id) return;
  try {
    const r = await api.logInfo(id);
    if (applyLog(ui, id, { text: r.text || t('noOutput'), engineLog: r.engineLog }, logEls())) {
      el('log-text').scrollTop = el('log-text').scrollHeight;
    }
  } catch (err) {
    failLog(ui, id, logEls());
    fail(err);
  }
  show('log-engine-row', el('log-engine').textContent !== '');
}

// ——— рантаймы (§11 п. 1–3, 9) ———

export function renderRuntimes(view) {
  const ro = runtimesReadOnly(view);
  show('rt-readonly', ro);
  show('rt-add', !ro);
  if (ro) closeRuntimeForm();
  const keys = ['colName', 'colKind', 'colDir', 'colVersion', 'colState', 'colModelsDirs', 'colModels'];
  const body = el('runtimes-body');
  body.replaceChildren();
  ((view && view.runtimes) || []).forEach((r, i) => {
    const tr = make('tr');
    const state = make('td');
    state.append(make('span', r.available ? t('rtAvailable') : t('rtUnavailable', r.problem), r.available ? 'st st-loaded' : 'st st-failed'));
    if (r.stale) state.append(make('p', t('rtStale'), 'note'));
    const models = r.models || [];
    tr.append(make('td', r.id, 'mono'), make('td', t(`kind_${r.kind}`)), make('td', r.dir, 'mono'), make('td', r.version || '—'), state,
      make('td', (r.models_dirs || []).join('\n'), 'mono lines'), make('td', models.length));
    const acts = make('td', null, 'acts');
    for (const a of runtimeActions(view)) {
      if (a === 'edit') acts.append(button(t('edit'), () => startRuntimeForm(i)));
      else if (a === 'delete') {
        const b = button(t('delete'), () => onDeleteRuntime(i), 'danger');
        if (models.length > 0) {
          b.disabled = true;
          b.title = t('rtDeleteBlocked', models.join(', '));
        }
        acts.append(b);
      } else acts.append(button(t('rtFind'), () => findModels(r.id)));
    }
    keys.forEach((k, j) => tr.children[j].setAttribute('data-label', t(k)));
    for (const b of acts.children) b.setAttribute('aria-label', `${b.textContent}: ${r.id}`);
    tr.append(acts);
    body.append(tr);
  });
}

// openRuntimes — вкладка «Рантаймы»: вид перечитывается — доступность и stale меняются без смены ETag (папку вернули).
export async function openRuntimes() {
  showScreen('runtimes');
  await loadModels();
}

// ——— Клиенты (§10.8, §11 п. 11) ———

// openClients — экран «Клиенты» в любой сессии администратора: ключ клиента и модели перечитываются при каждом открытии.
// Панель скрыта (выход нажат, входа ещё нет) — запроса нет. До свежего ответа копирование и скачивание отключены,
// после ошибки — тоже: устаревший экспорт не уходит.
export async function openClients() {
  if (el('main').hidden) return;
  wireClients();
  showScreen('clients');
  if (!el('cl-addr').value) el('cl-addr').value = window.location.origin;
  if (!el('cl-name').value) el('cl-name').value = 'locallm';
  clearClients();
  const gen = ui.clientsGen;
  for (const id of CL_EXPORT) el(id).disabled = true;
  say(el('cl-state'), 'clLoading');
  let cs;
  try {
    cs = await api.clientSettings();
  } catch (err) {
    if (gen === ui.clientsGen) {
      say(el('cl-state'), 'clLoadFailed');
      fail(err);
    }
    return;
  }
  if (gen !== ui.clientsGen) return;
  say(el('cl-state'), '');
  ui.clients = cs;
  const sel = el('cl-oc-model');
  const keep = sel.value;
  sel.replaceChildren(...ui.clients.models.map((m) => option(m.id, m.id)));
  sel.value = ui.clients.models.some((m) => m.id === keep) ? keep : (ui.clients.models[0] || {}).id || '';
  renderClients();
}

function option(value, text) {
  const o = make('option', text);
  o.value = value;
  return o;
}

const OS_NAMES = { macos: 'macOS', linux: 'Linux', windows: 'Windows' };
const CL_EXPORT = ['cl-oc-copy', 'cl-oc-download', 'cl-oc-copy-block', 'cl-pi-copy', 'cl-pi-download', 'cl-pi-copy-entry',
  'cl-oc-model-copy', 'cl-pi-addr-copy', 'cl-pi-key-copy'];

// clearClients — выход или потеря авторизации: ключ клиента и тексты экспорта стираются из памяти и экрана, ответ
// запроса, начатого до этого, отбрасывается (clientsGen).
function clearClients() {
  ui.clients = null;
  ui.clientsGen++;
  for (const d of document.querySelectorAll('#screen-clients details')) d.open = false;
  for (const id of ['cl-opencode', 'cl-pi']) el(id).value = '';
  for (const id of ['cl-pi-key', 'cl-pi-addr', 'cl-oc-check', 'cl-pi-check', 'cl-oc-modelline']) el(id).textContent = '';
  say(el('cl-state'), '');
}

function wireClients() {
  if (el('cl-name').dataset.wired) return;
  el('cl-name').dataset.wired = '1';
  const os = clientOS(navigator.userAgent);
  for (const id of ['cl-oc-os', 'cl-pi-os']) {
    el(id).replaceChildren(...CLIENT_OSES.map((code) => option(code, OS_NAMES[code])));
    el(id).value = os;
  }
  for (const id of ['cl-addr', 'cl-name']) el(id).addEventListener('input', renderClients);
  for (const id of ['cl-oc-os', 'cl-pi-os', 'cl-oc-model']) el(id).addEventListener('change', renderClients);
  const copy = (btn, text) => el(btn).addEventListener('click', () => copyText(text()));
  copy('cl-oc-copy', () => el('cl-opencode').value);
  copy('cl-pi-copy', () => el('cl-pi').value);
  copy('cl-oc-copy-block', () => opencodeBlock(ui.clients, el('cl-addr').value, el('cl-name').value));
  copy('cl-pi-copy-entry', () => piEntry(ui.clients, el('cl-addr').value));
  copy('cl-oc-model-copy', () => el('cl-oc-modelline').textContent);
  copy('cl-pi-addr-copy', () => el('cl-pi-addr').textContent);
  copy('cl-pi-key-copy', () => el('cl-pi-key').textContent);
  el('cl-oc-download').addEventListener('click', () => downloadText(CLIENT_FILES.opencode, el('cl-opencode').value));
  el('cl-pi-download').addEventListener('click', () => downloadText(CLIENT_FILES.pi, el('cl-pi').value));
}

// renderSteps — шаги инструкции в ol; extra[ключ] — узел, который ставится в свой шаг. Текст шага — в span: перевод
// при смене языка не стирает вставленный узел. Узел, шага которого нет, ставится сразу после ol: он остаётся в
// документе (getElementById его находит), видимость задаёт вызывающий.
function renderSteps(ol, steps, extra) {
  const placed = new Set();
  ol.replaceChildren(...steps.map(([key, ...args]) => {
    const li = make('li');
    li.append(say(make('span'), key, ...args));
    if (extra[key]) {
      li.append(extra[key]);
      placed.add(key);
    }
    return li;
  }));
  for (const [key, node] of Object.entries(extra)) if (!placed.has(key)) ol.after(node);
}

function renderClients() {
  const cs = ui.clients;
  if (!cs) return;
  const addr = el('cl-addr').value;
  const name = el('cl-name').value;
  const ok = providerNameOk(name);
  say(el('cl-name-error'), ok ? '' : 'clNameBad');
  el('cl-opencode').value = opencodeText(cs, addr, name);
  el('cl-pi').value = piText(cs, addr);
  for (const id of CL_EXPORT) el(id).disabled = false;
  for (const id of ['cl-oc-download', 'cl-oc-copy', 'cl-oc-copy-block']) el(id).disabled = !ok;
  const model = el('cl-oc-model').value;
  const oc = clientGuide(el('cl-oc-os').value, name, model, cs.key);
  const pi = clientGuide(el('cl-pi-os').value, name, model, cs.key);
  const login = piKey(cs.key) === cs.key;
  renderSteps(el('cl-oc-steps'), oc.opencode, { clOc3: el('cl-oc-modelrow') });
  renderSteps(el('cl-pi-steps'), pi.pi, { clPi3: el('cl-pi-login') });
  el('cl-oc-modelline').textContent = oc.ocCheck ? oc.modelLine : '';
  el('cl-oc-model-copy').disabled = !oc.ocCheck;
  el('cl-oc-check').textContent = oc.ocCheck;
  el('cl-pi-check').textContent = pi.piCheck;
  el('cl-pi-login').hidden = !login;
  el('cl-pi-addr').textContent = login ? clientBase(addr) : '';
  el('cl-pi-key').textContent = login ? cs.key : '';
}

async function copyText(text) {
  if (!text) return;
  try {
    if (!window.isSecureContext || !navigator.clipboard) throw new Error('no clipboard');
    await navigator.clipboard.writeText(text);
  } catch {
    const area = make('textarea');
    area.value = text;
    document.body.append(area);
    area.select();
    const done = document.execCommand('copy');
    area.remove();
    if (!done) {
      setMessage(t('clCopyFailed'), true);
      return;
    }
  }
  setMessage(t('clCopied'));
}

function downloadText(name, text) {
  if (!text) return;
  const url = URL.createObjectURL(new Blob([text], { type: 'application/json' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function findModels(id) {
  showScreen('models');
  openScan(false, id);
}

export function closeRuntimeForm() {
  ui.rtForm = null;
  show('rt-form', false);
}

export function startRuntimeForm(index) {
  if (!ui.view || runtimesReadOnly(ui.view)) return;
  if (ui.view.mode !== 'file') {
    setMessage(t('migrateFirst'), true);
    return;
  }
  const orig = index >= 0 ? ui.view.runtimes[index] : null;
  // kind и dir — итог последней удачной проверки папки (у записи — её значения); argsText — общие флаги как показаны:
  // поле не меняли — в файл идёт прежний список посимвольно; broken — подтверждение записи поверх файла с ошибкой.
  ui.rtForm = { index, orig, kind: orig ? orig.kind : '', dir: orig ? orig.dir : '', etag: ui.viewEtag,
    argsText: formatArgs(orig && orig.default_args ? orig.default_args : []), broken: brokenFileConfirmText(ui.view),
    probe: null, suggested: '' };
  showScreen('runtimes');
  if (orig) say(el('rt-title'), 'rtTitle', orig.id);
  else say(el('rt-title'), 'rtNew');
  el('rt-dir').value = orig ? orig.dir : '';
  el('rt-id').value = orig ? orig.id : '';
  el('rt-id').readOnly = Boolean(orig); // модели ссылаются на рантайм по имени
  el('rt-args').value = ui.rtForm.argsText;
  say(el('rt-probe'), '');
  el('rt-probe').classList.toggle('error', false);
  el('rt-errors').replaceChildren();
  el('rt-dirs').replaceChildren();
  for (const d of orig ? runtimeDocDirs(orig) : []) addDirRow(d);
  show('rt-browse', browseVisible(ui.view));
  rtKindFields();
  show('rt-form', true);
  el('rt-dir').focus();
}

function rtKindFields() {
  const f = ui.rtForm;
  show('rt-args-row', f && f.kind === 'llama');
  // §5.3: у Strata без папок моделей поиск идёт в папке рантайма — показывается отдельно от списка
  const strata = Boolean(f && f.kind === 'strata');
  show('rt-dirs-default', strata);
  if (strata) say(el('rt-dirs-default'), 'rtDefaultRoot', el('rt-dir').value.trim() || f.dir);
  else say(el('rt-dirs-default'), '');
}

function addDirRow(value) {
  const row = make('div', null, 'row dir-row');
  const input = make('input', null, 'mono');
  input.type = 'text';
  input.spellcheck = false;
  input.value = value || '';
  input.setAttribute('aria-label', t('rtModelsDirs'));
  row.append(input);
  if (browseVisible(ui.view)) row.append(button(t('browse'), () => browseInto(input, false)));
  row.append(button(t('rtRemoveDir'), () => row.remove()));
  el('rt-dirs').append(row);
}

export async function browseInto(input, probe) {
  const f = ui.rtForm;
  try {
    const path = await api.browse(fsPath(input.value.trim())); // поле — в синтаксисе документа (%%), диалогу — путь (Q22)
    if (!path || ui.rtForm !== f) return; // форму закрыли или открыли другую, пока был открыт диалог
    input.value = docPath(path);
    if (probe) await onProbe();
  } catch (err) {
    fail(err);
  }
}

// onProbe — что хост видит в папке рантайма (§10.4): строка «Найдено: …» либо причина отказа. Итог относится к
// папке, которую проверяли, и к этой форме; проверка той же папки, что уже идёт, не повторяется. true — папка
// проверена и f.kind, f.dir — её итог.
export function onProbe() {
  const f = ui.rtForm;
  const dir = el('rt-dir').value.trim();
  if (!f || dir === '') return Promise.resolve(false);
  if (f.probe && f.probe.dir === dir) return f.probe.done;
  const probe = { dir };
  probe.done = probeDir(f, probe);
  f.probe = probe;
  return probe.done;
}

async function probeDir(f, probe) {
  const current = () => {
    if (ui.rtForm !== f || f.probe !== probe) return false;
    if (el('rt-dir').value.trim() === probe.dir) return true;
    f.probe = null;
    return false;
  };
  const line = el('rt-probe');
  line.classList.toggle('error', false);
  say(line, 'rtProbing');
  try {
    const r = await api.probe(probe.dir);
    if (!current()) return false;
    f.kind = r.kind;
    f.dir = probe.dir;
    let text = t('rtFound', t(`kind_${r.kind}`), r.version, r.found);
    if (!r.available) text += ` — ${r.problem}`;
    raw(line, text);
    // предложенное имя обновляется, пока его не меняли; папки моделей не подставляются: у Strata корень по умолчанию
    // — папка рантайма (§5.3), у llama предложений нет
    const id = el('rt-id');
    if (!f.orig && (!id.value.trim() || id.value.trim() === f.suggested)) id.value = r.suggested_id;
    f.suggested = r.suggested_id;
    rtKindFields();
    return true;
  } catch (err) {
    if (!current()) return false;
    f.probe = null; // следующее «Сохранить» проверит папку снова
    if (err.status === 401) {
      fail(err);
      return;
    }
    line.classList.toggle('error', true);
    raw(line, err.status === 422 ? detailsText(err) : errorText(err));
    return false;
  }
}

async function putRuntimes(doc, etag, done) {
  try {
    const { data } = await api.putModels(doc, etag);
    closeRuntimeForm();
    setMessage(savedText(data, done));
    await loadModels();
    return true;
  } catch (err) {
    if (err.status === 412) {
      setMessage(errorText(err), true);
      await loadModels();
      return false;
    }
    if (err.status === 422) {
      const list = el('rt-errors');
      list.replaceChildren();
      for (const d of err.detail && Array.isArray(err.detail.details) ? err.detail.details : []) {
        list.append(make('li', d.field ? `${d.field}: ${d.message}` : d.message));
      }
      setMessage(t('notSaved'), true);
      return false;
    }
    fail(err);
    return false;
  }
}

export async function onSaveRuntime() {
  const f = ui.rtForm;
  if (!f) return;
  // вид рантайма — только от проверки текущей папки: папку сменили — сначала её проверка (Q2)
  const dir = el('rt-dir').value.trim();
  if (f.dir !== dir || !f.kind) await onProbe();
  if (ui.rtForm !== f || f.dir !== dir || el('rt-dir').value.trim() !== dir || !f.kind) return;
  if (f.broken && !window.confirm(f.broken)) return;
  const argsText = el('rt-args').value;
  const fields = {
    id: el('rt-id').value.trim(),
    kind: f.kind,
    dir,
    modelsDirs: [...el('rt-dirs').children].map((row) => row.querySelector('input').value.trim()).filter((d) => d !== ''),
    // поле не меняли — прежний список как есть: parseArgs обрезал бы пробелы внутри значений, заданных вручную
    defaultArgs: f.orig && argsText === f.argsText ? [...(f.orig.default_args || [])] : parseArgs(argsText),
  };
  const rt = runtimeForSave(f.orig, fields);
  const index = f.index >= 0 ? f.index : ui.view.runtimes.length;
  el('rt-save').disabled = true;
  try {
    await putRuntimes(docWithRuntimes(ui.view, index, rt), f.etag, t('rtSaved', rt.id));
  } finally {
    el('rt-save').disabled = false;
  }
}

async function onDeleteRuntime(index) {
  if (!ui.view || ui.view.mode !== 'file') return;
  const r = ui.view.runtimes[index];
  if (!r || !window.confirm(t('rtConfirmDelete', r.id))) return;
  const broken = brokenFileConfirmText(ui.view);
  if (broken && !window.confirm(broken)) return;
  await putRuntimes(docWithRuntimes(ui.view, index, null), ui.viewEtag, t('rtDeleted', r.id));
}

// ——— запуск ———

function wire() {
  el('dismiss').addEventListener('click', () => setMessage(''));
  for (const id of ['search', 'filter']) el(id).addEventListener('input', () => filterRows());
  el('reset').addEventListener('click', () => {
    el('filter').value = el('search').value = '';
    filterRows();
    el('search').focus();
  });
  const tabs = [...document.querySelectorAll('[role=tab]')];
  tabs.forEach((tab, i) => {
    const panel = el(tab.getAttribute('aria-controls'));
    panel.setAttribute('role', 'tabpanel');
    panel.setAttribute('aria-labelledby', tab.id);
    tab.addEventListener('keydown', (e) => {
      const index = { ArrowLeft: i + 2, ArrowRight: i + 1, Home: 0, End: 2 }[e.key];
      if (index === undefined) return;
      e.preventDefault();
      const next = tabs[index % tabs.length];
      next.focus();
      next.click();
    });
  });
  const langSel = el('lang');
  for (const code of LANGS) {
    const o = make('option', LANG_NAMES[code]);
    o.value = code;
    o.lang = code;
    langSel.append(o);
  }
  langSel.value = lang();
  langSel.addEventListener('change', () => chooseLang(langSel.value));
  el('login-btn').addEventListener('click', onLogin);
  el('admin-key').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') onLogin();
  });
  el('pause-btn').addEventListener('click', onPause);
  el('unload-btn').addEventListener('click', () => command('unload', { force: false }, t('unloadStartedAll')));
  el('force-btn').addEventListener('click', onForce);
  el('logout-btn').addEventListener('click', onLogout);
  el('scan-btn').addEventListener('click', () => openScan(false));
  el('scan-close').addEventListener('click', () => {
    ui.scanGen++;
    ui.pickForEditor = false;
    show('scan', false);
  });
  el('ed-pick').addEventListener('click', () => openScan(true));
  el('ed-path').addEventListener('change', fillProjectors);
  el('ed-args').addEventListener('change', fillProjectors);
  el('ed-proj').addEventListener('change', onProjector);
  el('ed-add-profile').addEventListener('click', () => addProfileRow({ name: '', args: [] }, false));
  el('ed-save').addEventListener('click', onSave);
  el('ed-cancel').addEventListener('click', closeEditor);
  el('log-refresh').addEventListener('click', refreshLog);
  el('log-close').addEventListener('click', () => {
    ui.logModel = '';
    show('log', false);
  });
  el('tab-models').addEventListener('click', () => showScreen('models'));
  el('tab-runtimes').addEventListener('click', openRuntimes);
  el('tab-clients').addEventListener('click', openClients);
  el('rt-add').addEventListener('click', () => startRuntimeForm(-1));
  el('rt-dir').addEventListener('change', onProbe);
  el('rt-browse').addEventListener('click', () => browseInto(el('rt-dir'), true));
  el('rt-add-dir').addEventListener('click', () => addDirRow(''));
  el('rt-save').addEventListener('click', onSaveRuntime);
  el('rt-cancel').addEventListener('click', closeRuntimeForm);
  el('ed-rt').addEventListener('change', onRuntimeChange);
  el('ed-add-variant').addEventListener('click', () => addVariantRow({ name: '', logit_bias_file: '' }, null));
  document.addEventListener('visibilitychange', () => {
    if (ui.poller) ui.poller.visibilityChanged();
  });
}

async function boot() {
  initLang();
  translatePage();
  wire();
  const otp = takeOtp();
  if (otp) {
    try {
      await api.login({ otp });
      enterMain();
    } catch (err) {
      if (err.status === 401) showLogin('otpFailed');
      else showLogin('', errorText(err));
    }
    return;
  }
  if (api.token()) {
    enterMain();
    return;
  }
  showLogin('');
}

if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot);
else boot();
