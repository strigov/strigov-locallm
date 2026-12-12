import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  BROWSE_VISIBLE, PV12_FLAGS, applyFileVisible, applyLog, beginLog, brokenFileConfirmText, browseVisible, canForceUnload, contextLabel,
  contextOf, docFromView, docRuntimes, docVariants, docWithModel, docWithRuntimes, errorText, failLog, forceConfirmText, formatArgs,
  freshestFailed, gb, groupByRoot, kindText, localTime, modelForSave, newModelRuntime, parseArgs, parseField, parseFragment,
  projectorOf, relPath, rowsKey, runtimeActions, runtimeForSave, runtimesReadOnly, savedText, setContext, setProjector, statusLine,
  statusText, strataArgIssues, strataProfileIssues, suggestName, takeAddress, unavailableRuntimes, docPath,
  CLIENT_FILES, clientBase, clientGuide, clientOS, clientPaths, opencodeBlock, opencodeText, piEntry, piKey, piText, providerNameOk,
} from '../static/logic.js';

const MODEL_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

test('statusLine повторяет строку трея (§11.1)', () => {
  const st = (extra) => ({ state: 'empty', model: null, target: null, inflight: 0, paused: false, failed: [], ...extra });
  assert.equal(statusLine(st({})), 'Модель не загружена');
  assert.equal(statusLine(st({ failed: [{ model: 'b', retry_in_ms: 5000 }, { model: 'a', retry_in_ms: 90000 }] })),
    'Ошибка загрузки: a');
  assert.equal(statusLine(st({ state: 'loading', model: 'a' })), 'Загружается: a…');
  assert.equal(statusLine(st({ state: 'ready', model: 'a' })), 'Готова: a');
  assert.equal(statusLine(st({ state: 'ready', model: 'a', inflight: 2 })), 'Готова: a · отвечает (2)');
  assert.equal(statusLine(st({ state: 'draining', model: 'a', target: 'b' })), 'Заканчивает ответы: a → b');
  assert.equal(statusLine(st({ state: 'draining', model: 'a' })), 'Заканчивает ответы: a → выгрузка');
  assert.equal(statusLine(st({ state: 'draining', model: 'a', target: 'a' })), 'Заканчивает ответы: a → перезапуск');
  assert.equal(statusLine(st({ state: 'stopping', model: 'a' })), 'Выгружается: a…');
  assert.equal(statusLine(st({ state: 'wait_vram' })), 'Освобождается видеопамять…');
  assert.equal(statusLine(st({ state: 'ready', model: 'a', paused: true })), 'Пауза · Готова: a');
});

test('freshestFailed: больше всего retry_in_ms, при равенстве — первая по алфавиту', () => {
  assert.equal(freshestFailed([]), '');
  assert.equal(freshestFailed([{ model: 'c', retry_in_ms: 0 }]), '');
  assert.equal(freshestFailed([{ model: 'b', retry_in_ms: 1000 }, { model: 'a', retry_in_ms: 1000 }]), 'a');
  assert.equal(freshestFailed([{ model: 'a', retry_in_ms: 10 }, { model: 'z', retry_in_ms: 20 }]), 'z');
});

test('gb: ГБ с одним знаком после запятой', () => {
  assert.equal(gb(12288), '12,0 ГБ');
  assert.equal(gb(1536), '1,5 ГБ');
  assert.equal(gb(15974), '15,6 ГБ');
  assert.equal(gb(0), '0,0 ГБ');
  assert.equal(gb(null), '');
  assert.equal(gb(undefined), '');
});

test('parseArgs и formatArgs: строка — один аргумент (§10.3)', () => {
  assert.deepEqual(parseArgs('  -c \n\n 8192\r\n--chat-template-file\n C:\\models\\a b\\t.jinja  \n'),
    ['-c', '8192', '--chat-template-file', 'C:\\models\\a b\\t.jinja']);
  assert.deepEqual(parseArgs(''), []);
  assert.equal(formatArgs(['-c', '8192']), '-c\n8192');
  assert.equal(formatArgs(undefined), '');
});

test('suggestName: имя по файлу по правилу имени модели', () => {
  const cases = [
    ['C:\\models\\unsloth--Qwen3.8-27B-GGUF\\Qwen3.8-27B-UD-Q3_K_XL.gguf', [], 'qwen3.8-27b-ud-q3_k_xl'],
    ['D:\\m\\Big-Model-00001-of-00003.gguf', [], 'big-model'],
    ['C:\\m\\  Мой файл!!.gguf', [], 'model'],
    ['C:\\m\\-._abc.gguf', [], 'abc'],
    ['C:/m/my model (v2).GGUF', [], 'my-model-v2'],
    ['C:\\m\\Tiny.gguf', ['tiny', 'TINY-2'], 'tiny-3'],
    ['C:\\m\\' + 'a'.repeat(70) + '.gguf', [], 'a'.repeat(64)],
    ['C:\\m\\' + 'a'.repeat(70) + '.gguf', ['a'.repeat(64)], 'a'.repeat(62) + '-2'],
  ];
  for (const [path, taken, want] of cases) {
    const got = suggestName(path, taken);
    assert.equal(got, want, path);
    assert.match(got, MODEL_ID_RE, path);
  }
});

test('contextLabel: действующий контекст и значение после перезапуска', () => {
  assert.equal(contextLabel({ context_length: 8192, next: null }), '8192');
  assert.equal(contextLabel({ context_length: 8192, next: { context_length: 65536 } }), '8192 → 65536 после перезапуска');
  assert.equal(contextLabel({ context_length: 8192, next: { context_length: 8192 } }), '8192');
  assert.equal(contextLabel({ context_length: 0, next: null }), '—');
});

test('parseField: поля 422 после PUT', () => {
  const f = (model, part, profile = -1, arg = -1) => ({ model, part, profile, arg });
  assert.deepEqual(parseField('models[2]'), f(2, 'model'));
  assert.deepEqual(parseField('models[0].id'), f(0, 'id'));
  assert.deepEqual(parseField('models[1].path'), f(1, 'path'));
  assert.deepEqual(parseField('models[0].args'), f(0, 'args'));
  assert.deepEqual(parseField('models[0].args[3]'), f(0, 'args', -1, 3));
  assert.deepEqual(parseField('models[0].profiles'), f(0, 'profiles'));
  assert.deepEqual(parseField('models[0].profiles[1].name'), f(0, 'profile-name', 1));
  assert.deepEqual(parseField('models[0].profiles[1].args[0]'), f(0, 'profile-args', 1, 0));
  for (const bad of ['models.gemma.args[3]', '', 'models[x]', 'models[0].unknown']) {
    assert.equal(parseField(bad), null, bad);
  }
});

test('docFromView: документ PUT — копия вида в том же порядке', () => {
  const view = {
    models: [
      { id: 'a', path: 'C:\\m\\a.gguf', path_hand_only: false, args: ['-c', '8192'], args_hand_only: false,
        profiles: [{ name: 'long', args: ['-c', '65536'], hand_only: false }], hand_only_reasons: [], info: null, warnings: [] },
      { id: 'b', path: 'C:\\m\\b.gguf', args: [], profiles: [] },
    ],
  };
  const doc = docFromView(view);
  assert.deepEqual(doc, {
    models: [
      { id: 'a', path: 'C:\\m\\a.gguf', args: ['-c', '8192'], profiles: [{ name: 'long', args: ['-c', '65536'] }] },
      { id: 'b', path: 'C:\\m\\b.gguf', args: [], profiles: [] },
    ],
  });
  doc.models[0].args.push('x');
  doc.models[0].profiles[0].args.push('y');
  assert.deepEqual(view.models[0].args, ['-c', '8192']);
  assert.deepEqual(view.models[0].profiles[0].args, ['-c', '65536']);
});

test('projectorOf и setProjector', () => {
  assert.equal(projectorOf(['-c', '1', '--mmproj', 'C:\\p.gguf']), 'C:\\p.gguf');
  assert.equal(projectorOf(['-c', '1', '-mm', 'C:\\q.gguf']), 'C:\\q.gguf');
  assert.equal(projectorOf(['-c']), '');
  assert.equal(projectorOf(['--mmproj']), '');
  const args = ['-c', '8192', '--mmproj', 'C:\\old.gguf', '-mm', 'C:\\x.gguf'];
  assert.deepEqual(setProjector(args, 'C:\\new.gguf'), ['-c', '8192', '--mmproj', 'C:\\new.gguf']);
  assert.deepEqual(setProjector(args, ''), ['-c', '8192']);
  assert.deepEqual(args, ['-c', '8192', '--mmproj', 'C:\\old.gguf', '-mm', 'C:\\x.gguf']);
});

test('statusText и kindText', () => {
  assert.equal(statusText('loaded'), 'загружена');
  assert.equal(statusText('loading'), 'загружается');
  assert.equal(statusText('unloaded'), 'не загружена');
  assert.equal(statusText('failed'), 'ошибка загрузки');
  assert.equal(kindText('model'), 'модель');
  assert.equal(kindText('mmproj'), 'проектор');
  assert.equal(kindText('adapter'), 'адаптер');
  assert.equal(kindText('unknown'), 'неизвестно');
  assert.equal(kindText('other'), 'other');
});

test('errorText: 429, нет связи, известные и прочие коды', () => {
  assert.equal(errorText({ status: 429, code: 'too_many_attempts', message: 'x' }),
    'Слишком много неудачных попыток, подождите минуту');
  assert.equal(errorText({ status: 0, code: 'network_error', message: '' }), 'Нет связи с хостом');
  assert.equal(errorText({ status: 409, code: 'model_in_use', message: 'model "a" is in use' }),
    'Модель сейчас загружена или в очереди: сначала выгрузи её (model "a" is in use)');
  assert.equal(errorText({ status: 500, code: 'weird', message: 'boom' }), 'boom (weird)');
  assert.equal(errorText({ status: 502, code: '', message: '' }), 'Ошибка 502');
});

test('rowsKey не зависит от обратного отсчёта retry_in_ms', () => {
  const st = (retry, status) => ({ paused: false, config: { mode: 'file' }, models: [{ id: 'a', base: 'a', profile: '',
    status, context_length: 8192, default: true, failed: { exit_code: 1, message: 'boom', retry_in_ms: retry }, next: null }] });
  assert.equal(rowsKey(st(90000, 'failed')), rowsKey(st(89000, 'failed')));
  assert.notEqual(rowsKey(st(90000, 'failed')), rowsKey(st(90000, 'unloaded')));
  assert.notEqual(rowsKey({ ...st(1, 'failed'), paused: true }), rowsKey(st(1, 'failed')));
});

test('canForceUnload: только Ready и Draining', () => {
  assert.equal(canForceUnload({ state: 'ready' }), true);
  assert.equal(canForceUnload({ state: 'draining' }), true);
  for (const s of ['empty', 'loading', 'stopping', 'wait_vram']) assert.equal(canForceUnload({ state: s }), false, s);
});

test('localTime: местное время, неверная строка — пусто', () => {
  assert.equal(localTime('nope'), '');
  assert.match(localTime('2026-11-15T12:00:00Z'), /2026/);
});

test('groupByRoot и relPath: файлы по каталогам без учёта регистра', () => {
  const x = { path: 'C:\\Models\\a\\x.gguf' };
  const y = { path: 'D:\\m\\y.gguf' };
  const z = { path: 'C:\\models2\\z.gguf' };
  assert.deepEqual(groupByRoot(['C:\\models', 'D:\\m\\'], [x, y, z]),
    [{ root: 'C:\\models', files: [x] }, { root: 'D:\\m\\', files: [y] }, { root: '', files: [z] }]);
  assert.deepEqual(groupByRoot(['C:\\models'], []), [{ root: 'C:\\models', files: [] }]);
  assert.equal(relPath('C:\\models', 'C:\\Models\\a\\x.gguf'), 'a\\x.gguf');
  assert.equal(relPath('C:\\models', 'C:\\models2\\z.gguf'), 'C:\\models2\\z.gguf');
  assert.equal(relPath('', 'C:\\models2\\z.gguf'), 'C:\\models2\\z.gguf');
});

test('forceConfirmText и savedText', () => {
  assert.equal(forceConfirmText(3), 'Будут прерваны незаконченные ответы: 3. Продолжить?');
  assert.equal(forceConfirmText(0), 'Незаконченных ответов нет. Выгрузить модель?');
  assert.equal(savedText({ etag: 'x', restart_required: ['a', 'b'], warnings: [{ field: 'f', message: 'm' }] }, 'Сохранено'),
    'Сохранено. Нужен перезапуск: a, b. Предупреждений: 1');
  assert.equal(savedText({ etag: 'x', restart_required: [], warnings: [] }, 'Файл применён'), 'Файл применён');
});

test('brokenFileConfirmText: вопрос только при disk_errors (F2-B1)', () => {
  const text = 'Файл моделей на диске с ошибками. Запись заменит его последним рабочим вариантом, а испорченный файл останется рядом в копии .bak. Продолжить?';
  assert.equal(brokenFileConfirmText(null), '');
  assert.equal(brokenFileConfirmText({ mode: 'file', models: [] }), '');
  assert.equal(brokenFileConfirmText({ mode: 'file', models: [], disk_errors: [] }), '');
  assert.equal(brokenFileConfirmText({ mode: 'file', models: [], disk_errors: [{ field: '', message: 'yaml: line 3' }] }), text);
});

test('v3-new-model-runtime', () => {
  // newModelRuntime: имя единственного рантайма вида llama, иначе undefined (выбор рантайма — F8).
  assert.equal(newModelRuntime({ runtimes: [{ id: 'llama', kind: 'llama' }] }), 'llama');
  assert.equal(newModelRuntime({ runtimes: [{ id: 'q4', kind: 'strata' }, { id: 'l2', kind: 'llama' }] }), 'l2');
  assert.equal(newModelRuntime({ runtimes: [{ id: 'a', kind: 'llama' }, { id: 'b', kind: 'llama' }] }), undefined);
  assert.equal(newModelRuntime({ runtimes: [{ id: 'q4', kind: 'strata' }] }), undefined);
  assert.equal(newModelRuntime({ runtimes: [] }), undefined);
  assert.equal(newModelRuntime({}), undefined);
  // docFromView переносит runtime модели и не добавляет ключ, если его нет в виде.
  const doc = docFromView({ models: [
    { id: 'a', runtime: 'llama', path: 'C:\\m\\a.gguf', args: ['-c', '8192'], profiles: [] },
    { id: 'b', path: 'C:\\m\\b.gguf', args: [], profiles: [] },
  ] });
  assert.deepEqual(doc.models[0], { id: 'a', runtime: 'llama', path: 'C:\\m\\a.gguf', args: ['-c', '8192'], profiles: [] });
  assert.deepEqual(doc.models[1], { id: 'b', path: 'C:\\m\\b.gguf', args: [], profiles: [] });
  assert.equal('runtime' in doc.models[1], false);
});

// Вид GET /api/admin/models в форме F6: у a варианты с entries и hand_only, у b — [], у c ключа нет.
function viewF6() {
  return {
    runtimes: [{ id: 'llama', kind: 'llama' }],
    models: [
      { id: 'a', runtime: 'llama', path: 'C:\\m\\a.gguf', path_hand_only: false, args: ['-c', '8192'], args_hand_only: false,
        profiles: [{ name: 'long', args: ['-c', '65536'], hand_only: false }], hand_only_reasons: [], info: null, warnings: [],
        variants: [
          { name: 'ru-soft', logit_bias_file: 'C:\\m\\soft.json', entries: 205202, hand_only: false },
          { name: 'ru', logit_bias_file: 'C:\\m\\ban.json', entries: null, hand_only: true, problem: 'x' },
        ] },
      { id: 'b', runtime: 'llama', path: 'C:\\m\\b.gguf', args: [], profiles: [], variants: [] },
      { id: 'c', path: 'C:\\m\\c.gguf', args: [], profiles: [] },
    ],
  };
}

const PUT_MODEL_KEYS = ['id', 'runtime', 'path', 'args', 'profiles', 'variants'];
const A_VARIANTS = [{ name: 'ru-soft', logit_bias_file: 'C:\\m\\soft.json' }, { name: 'ru', logit_bias_file: 'C:\\m\\ban.json' }];

test('v3-keep-variants', () => {
  const view = viewF6();
  assert.deepEqual(docVariants(view.models[0]), A_VARIANTS);
  assert.deepEqual(docVariants(view.models[1]), []);
  assert.deepEqual(docVariants(view.models[2]), []);
  const doc = docFromView(view);
  assert.deepEqual(doc.models[0], { id: 'a', runtime: 'llama', path: 'C:\\m\\a.gguf', args: ['-c', '8192'],
    profiles: [{ name: 'long', args: ['-c', '65536'] }], variants: A_VARIANTS });
  assert.equal('variants' in doc.models[1], false);
  assert.equal('variants' in doc.models[2], false);
  assert.deepEqual(Object.keys(doc.models[0]), PUT_MODEL_KEYS);
  // Документ — копия: его изменение не меняет вид.
  doc.models[0].variants[0].name = 'x';
  doc.models[0].variants.push({ name: 'y', logit_bias_file: 'C:\\y.json' });
  assert.equal(view.models[0].variants[0].name, 'ru-soft');
  assert.equal(view.models[0].variants.length, 2);
  assert.equal(view.models[0].variants[1].entries, null);
});

test('v3-edit-keeps-variants', () => {
  const view = viewF6();
  // Правка самой a: модель редактора из полей формы, runtime и variants — из исходной модели документа.
  const doc = docFromView(view);
  const fields = { id: 'a', path: 'C:\\m\\a2.gguf', args: ['-c', '4096'], profiles: [{ name: 'long', args: ['-c', '32768'] }] };
  const a = modelForSave(doc.models[0], fields);
  assert.deepEqual(a, { id: 'a', runtime: 'llama', path: 'C:\\m\\a2.gguf', args: ['-c', '4096'],
    profiles: [{ name: 'long', args: ['-c', '32768'] }], variants: A_VARIANTS });
  assert.deepEqual(Object.keys(a), PUT_MODEL_KEYS);
  const putA = docWithModel(doc, 0, a);
  assert.deepEqual(putA.models[0].variants, A_VARIANTS);
  for (const m of putA.models) {
    for (const k of Object.keys(m)) assert.ok(PUT_MODEL_KEYS.includes(k), k);
    for (const v of m.variants || []) assert.deepEqual(Object.keys(v), ['name', 'logit_bias_file']);
  }
  // Правка соседней b: документ onSave сохраняет варианты a.
  const doc2 = docFromView(view);
  const b = modelForSave(doc2.models[1], { id: 'b', path: 'C:\\m\\b.gguf', args: ['-c', '2048'], profiles: [] });
  assert.deepEqual(b, { id: 'b', runtime: 'llama', path: 'C:\\m\\b.gguf', args: ['-c', '2048'], profiles: [] });
  const putB = docWithModel(doc2, 1, b);
  assert.deepEqual(putB.models[0].variants, A_VARIANTS);
  assert.deepEqual(putB.models.map((m) => m.id), ['a', 'b', 'c']);
  assert.deepEqual(putB.models[1], b);
  for (const m of putB.models) {
    for (const k of Object.keys(m)) assert.ok(PUT_MODEL_KEYS.includes(k), k);
    for (const v of m.variants || []) assert.deepEqual(Object.keys(v), ['name', 'logit_bias_file']);
  }
  assert.equal(doc2.models[1].args.length, 0); // docWithModel не меняет исходный документ
  // Новая модель: index = длина списка, runtime — из переданной заготовки, вариантов нет.
  const n = modelForSave({ runtime: 'llama' }, { id: 'n', path: 'C:\\m\\n.gguf', args: [], profiles: [] });
  assert.deepEqual(n, { id: 'n', runtime: 'llama', path: 'C:\\m\\n.gguf', args: [], profiles: [] });
  assert.deepEqual(docWithModel(doc2, 3, n).models.map((m) => m.id), ['a', 'b', 'c', 'n']);
  assert.deepEqual(modelForSave(null, { id: 'z', path: 'p', args: [], profiles: [] }), { id: 'z', path: 'p', args: [], profiles: [] });
  // modelForSave копирует варианты исходной модели.
  a.variants[0].name = 'changed';
  assert.equal(doc.models[0].variants[0].name, 'ru-soft');
});

test('Q7-renderRows-variant-no-edit-delete', async () => {
  const mkNode = (tag) => {
    const node = {
      tagName: tag,
      children: [],
      attrs: {},
      textContent: '',
      className: '',
      hidden: false,
      disabled: false,
      type: '',
      replaceChildren(...items) { this.children = [...items]; },
      append(...items) { this.children.push(...items); },
      setAttribute(k, v) { this.attrs[k] = v; },
      addEventListener() {},
      closest() { return { hidden: false }; },
    };
    return node;
  };
  const els = new Map([
    ['models-body', mkNode('tbody')],
    ['models-file', mkNode('span')],
    ['models-empty', mkNode('div')],
  ]);
  const prevDoc = globalThis.document;
  const prevWin = globalThis.window;
  globalThis.window = {};
  globalThis.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) { return els.get(id) || mkNode('div'); },
    createElement: mkNode,
  };
  try {
    const { renderRows } = await import('../static/app.js');
    renderRows({
      paused: false,
      config: { mode: 'file', models_file: 'C:\\models.yaml' },
      models: [
        { id: 'a', base: 'a', profile: '', variant: '', status: 'unloaded', context_length: 8192, default: false },
        { id: 'a-ru', base: 'a', profile: '', variant: 'ru', status: 'unloaded', context_length: 8192, default: false },
        { id: 'a-long', base: 'a', profile: 'long', variant: '', status: 'unloaded', context_length: 65536, default: false },
        { id: 'a-long-ru', base: 'a', profile: 'long', variant: 'ru', status: 'unloaded', context_length: 65536, default: false },
      ],
    });
    const rows = els.get('models-body').children;
    assert.equal(rows.length, 4);
    const btnLabels = (tr) => tr.children[4].children.map((b) => b.attrs['aria-label']);
    assert.deepEqual(btnLabels(rows[0]), ['Загрузить: a', 'Журнал: a', 'Изменить: a', 'Удалить: a']);
    // §11 п. 6: варианты — под своим именем запуска без кнопок загрузки и выгрузки; у профиля «Загрузить» остаётся.
    assert.deepEqual(btnLabels(rows[1]), ['Журнал: a-ru']);
    assert.deepEqual(btnLabels(rows[2]), ['Загрузить: a-long', 'Журнал: a-long']);
    assert.deepEqual(btnLabels(rows[3]), ['Журнал: a-long-ru']);
  } finally {
    globalThis.document = prevDoc;
    globalThis.window = prevWin;
  }
});

// ——— F8: панель v3 ———

// fakeDom — документ в памяти для app.js: узлы по id запоминаются, обработчики событий сохраняются (click() их
// вызывает), fetch записывает запросы и отвечает 200 {}. connectedOnly: getElementById, как в браузере, не находит
// узел, выпавший из документа (его предок вынут replaceChildren).
function fakeDom() {
  const nodes = new Map();
  const connected = (n) => {
    while (n.parent) n = n.parent;
    return !n.detached;
  };
  const mk = (tag) => ({
    tagName: tag, children: [], attrs: {}, dataset: {}, textContent: '', className: '', hidden: false, disabled: false,
    type: '', value: '', title: '', handlers: {},
    classList: { toggle() {}, add() {}, remove() {} },
    replaceChildren(...items) {
      for (const c of this.children) {
        if (!items.includes(c)) {
          c.parent = null;
          c.detached = true;
        }
      }
      this.children = [...items];
      for (const c of items) c.parent = this;
    },
    after(...items) {
      for (const c of items) {
        if (c.parent) c.parent.children = c.parent.children.filter((x) => x !== c);
        c.parent = this.parent;
        c.detached = this.detached;
        if (this.parent) this.parent.children.splice(this.parent.children.indexOf(this) + 1, 0, c);
      }
    },
    append(...items) {
      this.children.push(...items);
      for (const c of items) c.parent = this;
    },
    remove() {
      if (this.parent) this.parent.children = this.parent.children.filter((c) => c !== this);
      this.parent = null;
    },
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(ev, fn) { (this.handlers[ev] ||= []).push(fn); },
    closest() { return { hidden: false }; },
    focus() {},
    scrollIntoView() {},
    // селекторы '.класс' и 'тег' по потомкам
    querySelectorAll(sel) {
      const out = [];
      const hit = (n) => (sel.startsWith('.') ? String(n.className).split(' ').includes(sel.slice(1)) : n.tagName === sel);
      const walk = (n) => {
        for (const c of n.children || []) {
          if (hit(c)) out.push(c);
          walk(c);
        }
      };
      walk(this);
      return out;
    },
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
  });
  const calls = [];
  const doc = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) {
      if (!nodes.has(id)) nodes.set(id, mk('div'));
      const n = nodes.get(id);
      return dom.connectedOnly && !connected(n) ? null : n;
    },
    createElement: mk,
    querySelectorAll: () => [],
    documentElement: {},
  };
  const routes = []; // (url, init) => Response | null: первый непустой ответ
  const fetchFn = async (url, init) => {
    calls.push({ url, init });
    for (const r of routes) {
      const resp = await r(url, init);
      if (resp) return resp;
    }
    return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
  };
  const dom = { doc, nodes, calls, fetchFn, routes, connectedOnly: false };
  return dom;
}

// withDom — app.js над fakeDom; глобальные document, window и fetch возвращаются после fn.
async function withDom(fn) {
  const dom = fakeDom();
  const prev = [globalThis.document, globalThis.window, globalThis.fetch];
  globalThis.document = dom.doc;
  globalThis.window = { confirm: () => true };
  globalThis.fetch = dom.fetchFn;
  try {
    const app = await import('../static/app.js');
    await fn(app, dom);
  } finally {
    [globalThis.document, globalThis.window, globalThis.fetch] = prev;
  }
}

// buttonsIn — все кнопки поддерева node.
function buttonsIn(node) {
  const out = [];
  const walk = (n) => {
    if (n.tagName === 'button') out.push(n);
    for (const c of n.children || []) walk(c);
  };
  walk(node);
  return out;
}

async function click(b) {
  await Promise.all((b.handlers.click || []).map((h) => h()));
}

test('v3-go-fragment', () => {
  // AC23, §12.2: otp, lang и go — из одного фрагмента; неизвестное go игнорируется.
  assert.deepEqual(parseFragment('#otp=Ab_9-x&lang=en&go=runtimes'), { otp: 'Ab_9-x', lang: 'en', go: 'runtimes' });
  assert.deepEqual(parseFragment('#otp=c&go=add-runtime'), { otp: 'c', lang: '', go: 'add-runtime' });
  assert.deepEqual(parseFragment('#otp=c&lang=zh&go=settings'), { otp: 'c', lang: 'zh', go: '' });
  assert.deepEqual(parseFragment(''), { otp: '', lang: '', go: '' });
  // «Прочитать и очистить»: go уже прочитан, а в адресной строке фрагмента нет.
  const loc = { hash: '#otp=Ab_9-x&lang=en&go=runtimes', search: '', pathname: '/ui/' };
  const hist = {
    urls: [],
    replaceState(state, title, url) {
      this.urls.push(url);
      loc.hash = '';
      loc.search = '';
    },
  };
  assert.deepEqual(takeAddress(loc, hist), { otp: 'Ab_9-x', go: 'runtimes' });
  assert.equal(loc.hash, '');
  assert.deepEqual(hist.urls, ['/ui/']);
  // go без otp тоже очищается; запрос ?otp= читается, как в v2.
  const loc2 = { hash: '#go=add-runtime', search: '', pathname: '/ui/' };
  const hist2 = { urls: [], replaceState(s, t, url) { this.urls.push(url); loc2.hash = ''; } };
  assert.deepEqual(takeAddress(loc2, hist2), { otp: '', go: 'add-runtime' });
  assert.equal(loc2.hash, '');
  const loc3 = { hash: '', search: '?otp=q1', pathname: '/ui/' };
  const hist3 = { urls: [], replaceState(s, t, url) { this.urls.push(url); loc3.search = ''; } };
  assert.deepEqual(takeAddress(loc3, hist3), { otp: 'q1', go: '' });
  assert.deepEqual(hist3.urls, ['/ui/']);
  // Пустой адрес — replaceState не вызывается.
  const hist4 = { urls: [], replaceState(s, t, url) { this.urls.push(url); } };
  assert.deepEqual(takeAddress({ hash: '', search: '', pathname: '/ui/' }, hist4), { otp: '', go: '' });
  assert.deepEqual(hist4.urls, []);
});

// Вид GET /api/admin/models v3: рантайм llama с моделью a, рантайм Strata s с моделью q, недоступный gone без моделей.
function viewF8(local) {
  return {
    version: 2,
    local,
    mode: 'file',
    runtimes: [
      { id: 'llama', kind: 'llama', dir: 'C:\\llama', exe: 'llama-server.exe', models_dirs: ['C:\\models'],
        default_args: ['-ngl', '99'], implicit: false, available: true, stale: false, problem: '', version: '', models: ['a'] },
      { id: 's', kind: 'strata', dir: 'C:\\Strata-Q4', exe: '', models_dirs: ['C:\\Strata-Q4'], default_args: null,
        implicit: false, available: true, stale: false, problem: '', version: '0.1.75.2', models: ['q'] },
      { id: 'gone', kind: 'llama', dir: 'D:\\gone', exe: '', models_dirs: [], default_args: null, implicit: false,
        available: false, stale: true, problem: 'folder does not exist', version: '', models: [] },
    ],
    models: [
      { id: 'a', runtime: 'llama', kind: 'llama', path: 'C:\\models\\a.gguf', args: ['-c', '8192'], profiles: [], variants: [] },
      { id: 'q', runtime: 's', kind: 'strata', path: 'C:\\Strata-Q4\\install\\q.json', args: ['--max-context', '262144'],
        profiles: [], variants: [{ name: 'ru', logit_bias_file: 'C:\\Strata-Q4\\ru.json', entries: 2, hand_only: false }] },
    ],
  };
}

test('v3-runtimes-readonly', async () => {
  // AC24, §11 п. 3: сессия не с ПК — только чтение, кнопок изменения и «Обзор…» нет.
  assert.equal(runtimesReadOnly(viewF8(false)), true);
  assert.equal(runtimesReadOnly(viewF8(true)), false);
  assert.equal(runtimesReadOnly({}), true);
  assert.equal(runtimesReadOnly(null), true);
  const v = viewF8(false);
  assert.deepEqual(runtimeActions(v), ['find']);
  assert.deepEqual(runtimeActions(viewF8(true)), ['edit', 'delete', 'find']);
  await withDom(async (app, dom) => {
    app.renderRuntimes(viewF8(false));
    const note = dom.nodes.get('rt-readonly');
    assert.equal(note.hidden, false);
    assert.equal(dom.nodes.get('rt-add').hidden, true);
    const rows = dom.nodes.get('runtimes-body').children;
    assert.equal(rows.length, 3);
    for (const tr of rows) {
      assert.deepEqual(buttonsIn(tr).map((b) => b.textContent), ['Найти модели']);
    }
    assert.equal(buttonsIn(dom.nodes.get('runtimes-body')).some((b) => /Изменить|Удалить|Обзор/.test(b.textContent)), false);
    // Сессия с ПК: кнопки есть; «Удалить» неактивна, пока у рантайма есть модели, подсказка их называет.
    app.renderRuntimes(viewF8(true));
    assert.equal(dom.nodes.get('rt-readonly').hidden, true);
    assert.equal(dom.nodes.get('rt-add').hidden, false);
    const local = dom.nodes.get('runtimes-body').children;
    assert.deepEqual(buttonsIn(local[0]).map((b) => [b.textContent, b.disabled]),
      [['Изменить', false], ['Удалить', true], ['Найти модели', false]]);
    assert.match(buttonsIn(local[0])[1].title, /\ba\b/);
    assert.deepEqual(buttonsIn(local[2]).map((b) => [b.textContent, b.disabled]),
      [['Изменить', false], ['Удалить', false], ['Найти модели', false]]);
  });
});

test('v3-put-runtimes', () => {
  const view = viewF8(true);
  const RT_KEYS = ['id', 'kind', 'dir', 'exe', 'models_dirs', 'default_args'];
  const rts = docRuntimes(view);
  assert.deepEqual(rts, [
    { id: 'llama', kind: 'llama', dir: 'C:\\llama', exe: 'llama-server.exe', models_dirs: ['C:\\models'], default_args: ['-ngl', '99'] },
    // Q3: вычисленный корень Strata (models_dirs вида = [dir]) в документ не пишется
    { id: 's', kind: 'strata', dir: 'C:\\Strata-Q4', exe: '', models_dirs: [], default_args: null },
    { id: 'gone', kind: 'llama', dir: 'D:\\gone', exe: '', models_dirs: [], default_args: null },
  ]);
  for (const r of rts) assert.deepEqual(Object.keys(r), RT_KEYS);
  rts[0].models_dirs.push('x');
  assert.deepEqual(view.runtimes[0].models_dirs, ['C:\\models']); // копия
  // Новый рантайм Strata из формы: default_args не передаются, exe пустой.
  const added = runtimeForSave(null, { id: 'strata-qfn', kind: 'strata', dir: 'C:\\Strata-QFN', modelsDirs: ['C:\\Strata-QFN'],
    defaultArgs: ['--ignored'] });
  assert.deepEqual(added, { id: 'strata-qfn', kind: 'strata', dir: 'C:\\Strata-QFN', exe: '', models_dirs: ['C:\\Strata-QFN'],
    default_args: null });
  // Правка llama: exe прежний, общие флаги из формы; пустое поле при прежнем null — null.
  const llama = runtimeForSave(view.runtimes[0], { id: 'llama', kind: 'llama', dir: 'C:\\llama2', modelsDirs: ['C:\\models', 'D:\\m'],
    defaultArgs: ['-ngl', '80'] });
  assert.deepEqual(llama, { id: 'llama', kind: 'llama', dir: 'C:\\llama2', exe: 'llama-server.exe',
    models_dirs: ['C:\\models', 'D:\\m'], default_args: ['-ngl', '80'] });
  assert.equal(runtimeForSave(view.runtimes[2], { id: 'gone', kind: 'llama', dir: 'D:\\gone', modelsDirs: [], defaultArgs: [] })
    .default_args, null);
  assert.deepEqual(runtimeForSave(view.runtimes[0], { id: 'llama', kind: 'llama', dir: 'C:\\llama', modelsDirs: [], defaultArgs: [] })
    .default_args, []);
  // Документ PUT: раздел runtimes и модели вида (с вариантами) в том же порядке.
  const doc = docWithRuntimes(view, 3, added);
  assert.deepEqual(Object.keys(doc), ['runtimes', 'models']);
  assert.deepEqual(doc.runtimes.map((r) => r.id), ['llama', 's', 'gone', 'strata-qfn']);
  assert.deepEqual(doc.runtimes[3], added);
  assert.deepEqual(doc.models, docFromView(view).models);
  assert.deepEqual(doc.models[1].variants, [{ name: 'ru', logit_bias_file: 'C:\\Strata-Q4\\ru.json' }]);
  const edited = docWithRuntimes(view, 0, llama);
  assert.deepEqual(edited.runtimes.map((r) => r.dir), ['C:\\llama2', 'C:\\Strata-Q4', 'D:\\gone']);
  const removed = docWithRuntimes(view, 2, null);
  assert.deepEqual(removed.runtimes.map((r) => r.id), ['llama', 's']);
  for (const r of [...doc.runtimes, ...edited.runtimes, ...removed.runtimes]) assert.deepEqual(Object.keys(r), RT_KEYS);
  // Документ сохранения модели по-прежнему без раздела runtimes (§10.3: берётся из опорного).
  assert.equal('runtimes' in docFromView(view), false);
});

test('v3-apply-file-button', async () => {
  // H33 (в), AC13, §11 п. 10: «Применить файл» на «Моделях» и «Рантаймах» в режиме file при out_of_sync: false.
  const st = (mode) => ({ config: { mode, out_of_sync: false }, models: [], runtimes: [] });
  assert.equal(applyFileVisible(st('file')), true);
  assert.equal(applyFileVisible(st('legacy')), false);
  await withDom(async (app, dom) => {
    app.renderToolbars(st('file'));
    for (const id of ['models-apply', 'runtimes-apply']) {
      const apply = buttonsIn(dom.nodes.get(id));
      assert.deepEqual(apply.map((b) => b.textContent), ['Применить файл'], id);
      await click(apply[0]);
    }
    const reloads = dom.calls.filter((c) => c.url === '/api/admin/models/reload');
    assert.deepEqual(reloads.map((c) => [c.init.method, c.init.body]), [['POST', '{}'], ['POST', '{}']]);
    app.renderToolbars(st('legacy'));
    for (const id of ['models-apply', 'runtimes-apply']) assert.deepEqual(buttonsIn(dom.nodes.get(id)), [], id);
  });
});

test('v3-pv12-flags', () => {
  // PV12 (§5.6): ровно восемь флагов в порядке спеки; у каждого одно значение ^[A-Za-z0-9._-]{1,32}$.
  assert.deepEqual(PV12_FLAGS, ['--max-context', '--kv', '--kv-resident', '--prefill', '--spec', '--spec-min-p',
    '--vram-reserve-mib', '--expert-cache']);
  assert.deepEqual(strataArgIssues(['--max-context', '262144', '--kv', 'int8', '--spec-min-p', '0.5']), []);
  assert.deepEqual(strataArgIssues([]), []);
  assert.deepEqual(strataArgIssues(['--batch', '4']), [0]);
  assert.deepEqual(strataArgIssues(['--kv']), [0]);
  assert.deepEqual(strataArgIssues(['--kv', 'C:\\x']), [0]);
  assert.deepEqual(strataArgIssues(['--kv', 'a'.repeat(33)]), [0]);
  assert.deepEqual(strataArgIssues(['--kv', 'int8', 'fp16', 'x']), [2, 3]);
  assert.deepEqual(strataArgIssues(['int8', '--kv', 'int8']), [0]);
  // «Контекст» (§11 п. 4): значение --max-context и его запись первой группой args.
  assert.equal(contextOf(['--kv', 'int8', '--max-context', '131072']), '131072');
  assert.equal(contextOf(['--kv', 'int8']), '');
  assert.deepEqual(setContext(['--kv', 'int8', '--max-context', '8192'], '262144'), ['--max-context', '262144', '--kv', 'int8']);
  assert.deepEqual(setContext(['--kv', 'int8', '--max-context', '8192'], ''), ['--kv', 'int8']);
  assert.deepEqual(setContext([], ' 65536 '), ['--max-context', '65536']);
});

test('v3-browse-visibility', () => {
  // S14 (08): пройден — кнопка «Обзор…» видна; только у сессии с ПК (§11 п. 3, п. 9).
  assert.equal(BROWSE_VISIBLE, true);
  assert.equal(browseVisible({ local: true }), true);
  assert.equal(browseVisible({ local: false }), false);
  assert.equal(browseVisible(null), false);
});

test('v3-log-footer', () => {
  // ПР10: путь журнала движка под хвостом выбранного имени; поздний ответ прежнего имени отбрасывается.
  const ui = { logModel: '' };
  const els = { text: { textContent: 'old tail' }, engine: { textContent: 'C:\\old.log' } };
  beginLog(ui, 'strata-m', els);
  assert.equal(ui.logModel, 'strata-m');
  assert.deepEqual([els.text.textContent, els.engine.textContent], ['', '']);
  applyLog(ui, 'strata-m', { text: 'strata tail', engineLog: 'C:\\Журналы\\strata-m-71.engine.log' }, els);
  assert.equal(els.engine.textContent, 'C:\\Журналы\\strata-m-71.engine.log');
  assert.equal(els.text.textContent, 'strata tail');
  beginLog(ui, 'llama-a', els); // до ответа
  assert.equal(ui.logModel, 'llama-a');
  assert.deepEqual([els.text.textContent, els.engine.textContent], ['', '']);
  failLog(ui, 'llama-a', els);
  assert.equal(els.engine.textContent, '');
  applyLog(ui, 'strata-m', { text: 'late strata tail', engineLog: 'C:\\Журналы\\strata-m-71.engine.log' }, els);
  assert.deepEqual([els.text.textContent, els.engine.textContent], ['', '']);
  applyLog(ui, 'llama-a', { text: 'llama tail', engineLog: '' }, els);
  assert.deepEqual([els.text.textContent, els.engine.textContent], ['llama tail', '']);
  failLog(ui, 'strata-m', els); // ошибка прежнего имени не трогает текущее
  assert.deepEqual([els.text.textContent, els.engine.textContent], ['llama tail', '']);
});

test('v3-unavailable-runtimes', () => {
  // §11 п. 6–7: баннер называет недоступные рантаймы по состоянию.
  assert.deepEqual(unavailableRuntimes({ runtimes: [{ id: 'a', available: true }, { id: 'b', available: false },
    { id: 'c', available: false }] }), ['b', 'c']);
  assert.deepEqual(unavailableRuntimes({}), []);
});

test('v3-render-rows-runtime', async () => {
  // §11 п. 6: метка рантайма у строки; у модели недоступного рантайма — «рантайм недоступен» и неактивная «Загрузить»;
  // загруженный вариант — без «Выгрузить» и «Перезапустить».
  await withDom(async (app, dom) => {
    app.renderRows({
      paused: false,
      config: { mode: 'file', models_file: 'C:\\models.yaml' },
      runtimes: [{ id: 'llama', kind: 'llama', available: true }, { id: 'gone', kind: 'strata', available: false }],
      models: [
        { id: 'a', base: 'a', profile: '', variant: '', runtime: 'llama', kind: 'llama', status: 'unloaded', context_length: 8192 },
        { id: 'q', base: 'q', profile: '', variant: '', runtime: 'gone', kind: 'strata', status: 'unloaded', context_length: 0 },
        { id: 'a-ru', base: 'a', profile: '', variant: 'ru', runtime: 'llama', kind: 'llama', status: 'loaded', context_length: 8192 },
      ],
    });
    const rows = dom.nodes.get('models-body').children;
    assert.equal(rows.length, 3);
    const tags = (tr) => tr.children[3].children.map((n) => [n.textContent, n.className]);
    assert.deepEqual(tags(rows[0]), [['рантайм: llama', 'tag']]);
    assert.deepEqual(tags(rows[1]), [['рантайм: gone', 'tag'], ['рантайм недоступен', 'tag bad']]);
    const btns = (tr) => buttonsIn(tr).map((b) => [b.textContent, b.disabled]);
    assert.deepEqual(btns(rows[0]), [['Загрузить', false], ['Журнал', false], ['Изменить', false], ['Удалить', false]]);
    assert.deepEqual(btns(rows[1]), [['Загрузить', true], ['Журнал', false], ['Изменить', false], ['Удалить', false]]);
    assert.deepEqual(btns(rows[2]), [['Журнал', false]]);
  });
});

test('v3-pv12-profiles', () => {
  // §11 п. 4: у профилей модели Strata — то же правило PV12, что у args модели; профиль без изменений не проверяется
  // (его args могли прийти из файла и помечены «только вручную»).
  const orig = { profiles: [{ name: 'long', args: ['--max-context', '262144'] }, { name: 'old', args: ['--batch', '4'] }] };
  const m = (profiles) => ({ profiles });
  assert.deepEqual(strataProfileIssues(orig, m(orig.profiles)), []);
  assert.deepEqual(strataProfileIssues(orig, m([{ name: 'long', args: ['--max-context', '262144', '--batch', '4'] },
    { name: 'old', args: ['--batch', '4'] }])), [0]);
  assert.deepEqual(strataProfileIssues(orig, m([{ name: 'long', args: ['--kv', 'int8'] }, { name: 'new', args: ['--kv'] },
    { name: 'ok', args: ['--spec', 'on'] }])), [1]);
  assert.deepEqual(strataProfileIssues(null, m([{ name: 'a', args: ['--threads', '8'] }, { name: 'b', args: [] }])), [0]);
});

// ——— форма рантайма (раунд 2 ревью F8) ———

function jsonResp(body, status = 200, headers = {}) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });
}
// serveView — GET /api/admin/models отдаёт box.view с ETag box.etag (меняются по ходу теста).
function serveView(dom, box) {
  dom.routes.push((url, init) => (url === '/api/admin/models' && init.method === 'GET'
    ? jsonResp(box.view, 200, { ETag: box.etag }) : null));
}
const PROBES = {
  'C:\\Strata-New': { kind: 'strata', version: '0.1.75.2', found: 'strata.exe', available: true, problem: '', suggested_id: 'strata',
    models_dirs: ['C:\\Strata-New'] },
  'C:\\Strata-Q5': { kind: 'strata', version: '0.1.75.2', found: 'strata.exe', available: true, problem: '', suggested_id: 'strata-2',
    models_dirs: ['C:\\Strata-Q5'] },
  'C:\\llama-b': { kind: 'llama', version: '', found: 'llama-server.exe', available: true, problem: '', suggested_id: 'llama-2',
    models_dirs: [] },
};
function serveProbe(dom) {
  dom.routes.push((url, init) => (url === '/api/admin/runtimes/probe' ? jsonResp(PROBES[JSON.parse(init.body).dir]) : null));
}
const puts = (dom) => dom.calls.filter((c) => c.url === '/api/admin/models' && c.init.method === 'PUT');
const probes = (dom) => dom.calls.filter((c) => c.url === '/api/admin/runtimes/probe').map((c) => JSON.parse(c.init.body).dir);

test('v3-rt-save-broken-file', async () => {
  // Q1: файл с ошибкой на диске — перед записью рантайма то же подтверждение, что при удалении; отказ — без PUT.
  await withDom(async (app, dom) => {
    const box = { view: { ...viewF8(true), disk_errors: [{ field: '', message: 'yaml: line 3' }] }, etag: '"e1"' };
    serveView(dom, box);
    await app.loadModels();
    app.startRuntimeForm(0);
    const asked = [];
    window.confirm = (text) => {
      asked.push(text);
      return false;
    };
    await app.onSaveRuntime();
    assert.equal(asked.length, 1);
    assert.equal(puts(dom).length, 0);
    window.confirm = () => true;
    await app.onSaveRuntime();
    assert.equal(puts(dom).length, 1);
    assert.equal(puts(dom)[0].init.headers['If-Match'], '"e1"');
  });
});

test('v3-rt-probe-follows-dir', async () => {
  // Q2: вид рантайма — от проверки текущей папки формы; смена папки перед «Сохранить» — новая проверка, обновлённое
  // предложенное имя; незавершённая проверка той же папки не повторяется.
  await withDom(async (app, dom) => {
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    serveProbe(dom);
    await app.loadModels();
    app.startRuntimeForm(-1);
    dom.nodes.get('rt-dir').value = 'C:\\Strata-New';
    await app.onProbe();
    assert.equal(dom.nodes.get('rt-id').value, 'strata');
    assert.equal(dom.nodes.get('rt-dirs').children.length, 0); // корень Strata по умолчанию не записывается в список
    dom.nodes.get('rt-dir').value = 'C:\\llama-b';
    await app.onSaveRuntime();
    assert.deepEqual(probes(dom), ['C:\\Strata-New', 'C:\\llama-b']);
    assert.equal(puts(dom).length, 1);
    assert.deepEqual(JSON.parse(puts(dom)[0].init.body).runtimes[3],
      { id: 'llama-2', kind: 'llama', dir: 'C:\\llama-b', exe: '', models_dirs: [], default_args: null });

    app.startRuntimeForm(-1);
    dom.nodes.get('rt-dir').value = 'C:\\Strata-New';
    const pending = app.onProbe(); // «change» поля при нажатии «Сохранить»
    await app.onSaveRuntime();
    await pending;
    assert.deepEqual(probes(dom), ['C:\\Strata-New', 'C:\\llama-b', 'C:\\Strata-New']);
    assert.deepEqual(JSON.parse(puts(dom)[1].init.body).runtimes[3],
      { id: 'strata', kind: 'strata', dir: 'C:\\Strata-New', exe: '', models_dirs: [], default_args: null });
  });
});

test('v3-rt-strata-default-root', async () => {
  // Q3: у Strata без models_dirs вычисленный корень (папка рантайма) показывается отдельно и не записывается в файл.
  const doc = docRuntimes(viewF8(true));
  assert.deepEqual(doc[1].models_dirs, []);
  assert.deepEqual(doc[0].models_dirs, ['C:\\models']);
  await withDom(async (app, dom) => {
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    serveProbe(dom);
    await app.loadModels();
    app.startRuntimeForm(1);
    assert.equal(dom.nodes.get('rt-dirs').children.length, 0);
    assert.equal(dom.nodes.get('rt-dirs-default').hidden, false);
    assert.match(dom.nodes.get('rt-dirs-default').textContent, /C:\\Strata-Q4/);
    dom.nodes.get('rt-dir').value = 'C:\\Strata-Q5';
    await app.onSaveRuntime();
    const body = JSON.parse(puts(dom)[0].init.body);
    assert.deepEqual(body.runtimes[1], { id: 's', kind: 'strata', dir: 'C:\\Strata-Q5', exe: '', models_dirs: [], default_args: null });
    assert.deepEqual(body.runtimes[0].models_dirs, ['C:\\models']);
    app.startRuntimeForm(0);
    assert.equal(dom.nodes.get('rt-dirs-default').hidden, true);
  });
});

test('v3-runtimes-tab-reloads', async () => {
  // Q4: вкладка «Рантаймы» перечитывает вид: папку вернули — состояние новое при прежнем ETag.
  await withDom(async (app, dom) => {
    const box = { view: viewF8(true), etag: '"e1"' };
    serveView(dom, box);
    await app.loadModels();
    const stateOf = () => dom.nodes.get('runtimes-body').children[2].children[4].children[0].className;
    assert.equal(stateOf(), 'st st-failed');
    const back = viewF8(true);
    back.runtimes[2] = { ...back.runtimes[2], available: true, stale: true, problem: '' };
    box.view = back;
    await app.openRuntimes();
    assert.equal(stateOf(), 'st st-loaded');
    assert.equal(dom.nodes.get('screen-runtimes').hidden, false);
  });
});

test('v3-rt-default-args-verbatim', async () => {
  // Q5: поле общих флагов не меняли — в файл идёт прежний список посимвольно (конечный пробел сохраняется).
  await withDom(async (app, dom) => {
    const view = viewF8(true);
    view.runtimes[0] = { ...view.runtimes[0], default_args: ['--override-kv', 'name=str:a b '] };
    serveView(dom, { view, etag: '"e1"' });
    await app.loadModels();
    app.startRuntimeForm(0);
    dom.nodes.get('rt-dirs').children[0].querySelector('input').value = 'C:\\models2';
    await app.onSaveRuntime();
    const rt = JSON.parse(puts(dom)[0].init.body).runtimes[0];
    assert.deepEqual(rt.models_dirs, ['C:\\models2']);
    assert.deepEqual(rt.default_args, ['--override-kv', 'name=str:a b ']);
    app.startRuntimeForm(0);
    dom.nodes.get('rt-args').value = '-ngl\n99';
    await app.onSaveRuntime();
    assert.deepEqual(JSON.parse(puts(dom)[1].init.body).runtimes[0].default_args, ['-ngl', '99']);
  });
});

test('v3-scan-groups', async () => {
  // Q6: общий поиск показывает группы рантаймов (файлы llama и run-конфиги Strata), счётчик — файлы и run-конфиги;
  // ответ без групп — прежний плоский список.
  const file = { path: 'C:\\models\\a.gguf', size_bytes: 1048576, kind: 'model', architecture: 'llama', name: 'a', context_train: 8192,
    split_count: 0, shards_ok: true, mmproj: [], used_by: [], error: '' };
  const cfg = (n) => ({ path: `C:\\Strata-Q4\\install\\${n}.json`, model_name: n, shape_title: '', context_length: 262144,
    vision: false, used_by: [], warning: '', error: '' });
  const grouped = { roots: ['C:\\models', 'C:\\Strata-Q4'], truncated: false, elapsed_ms: 5, files: [file], errors: [],
    runtimes: [{ id: 'llama', kind: 'llama', roots: ['C:\\models'], files: [file], configs: [], errors: [], truncated: false },
      { id: 's', kind: 'strata', roots: ['C:\\Strata-Q4'], files: [], configs: [cfg('q'), cfg('r')], errors: [], truncated: false }] };
  await withDom(async (app, dom) => {
    const box = { scan: grouped };
    dom.routes.push((url) => {
      if (url === '/api/admin/scan?runtime=s') return jsonResp({ ...grouped, roots: ['C:\\Strata-Q4'], files: [], runtimes: [grouped.runtimes[1]] });
      return url.startsWith('/api/admin/scan') ? jsonResp(box.scan) : null;
    });
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    await app.loadModels();
    await app.openScan(false, '');
    const list = dom.nodes.get('scan-list');
    assert.deepEqual(list.children.filter((n) => n.tagName === 'h3' && n.className === '').map((n) => n.textContent),
      ['llama · llama.cpp', 's · Strata']);
    assert.equal(buttonsIn(list).length, 3);
    assert.match(dom.nodes.get('scan-status').textContent, /: 3 /);
    await app.openScan(false, 's');
    assert.match(dom.nodes.get('scan-status').textContent, /: 2 /);
    box.scan = { roots: ['C:\\models'], truncated: false, elapsed_ms: 5, files: [file], errors: [] };
    await app.openScan(false, '');
    assert.match(dom.nodes.get('scan-status').textContent, /: 1 /);
    assert.equal(buttonsIn(list).length, 1);
  });
});

test('v3-rt-browse-late', async () => {
  // Q9: ответ диалога, пришедший после закрытия формы, не пишет в поле другой формы и не запускает probe.
  await withDom(async (app, dom) => {
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    let answer;
    dom.routes.push((url) => (url === '/api/admin/browse'
      ? new Promise((resolve) => { answer = () => resolve(jsonResp({ path: 'C:\\picked' })); }) : null));
    await app.loadModels();
    app.startRuntimeForm(-1);
    const late = app.browseInto(dom.nodes.get('rt-dir'), true);
    await new Promise((r) => setTimeout(r, 10));
    app.closeRuntimeForm();
    app.startRuntimeForm(0);
    answer();
    await late;
    assert.equal(dom.nodes.get('rt-dir').value, 'C:\\llama');
    assert.deepEqual(probes(dom), []);
  });
});

test('v3-llama-effective-default-args', async () => {
  // Q4: llama без default_args в models.yaml v2 показывает встроенный список (builtin_default_args),
  // а не старые llama.default_args из locallm.yaml; явный [] показывает «(нет)».
  const builtin = ['-ngl', '99', '-np', '1', '-fa', 'on', '--cache-reuse', '256', '--no-webui'];
  const view = {
    version: 2,
    local: true,
    mode: 'file',
    default_args: ['--legacy-from-locallm'],
    builtin_default_args: builtin,
    runtimes: [
      { id: 'l-builtin', kind: 'llama', dir: 'C:\\llama1', exe: '', models_dirs: ['C:\\models'], default_args: null,
        implicit: false, available: true, stale: false, problem: '', version: '', models: ['m'] },
      { id: 'l-empty', kind: 'llama', dir: 'C:\\llama2', exe: '', models_dirs: ['C:\\models'], default_args: [],
        implicit: false, available: true, stale: false, problem: '', version: '', models: [] },
      { id: 'l-custom', kind: 'llama', dir: 'C:\\llama3', exe: '', models_dirs: ['C:\\models'], default_args: ['-ngl', '40'],
        implicit: false, available: true, stale: false, problem: '', version: '', models: [] },
    ],
    models: [
      { id: 'm', runtime: 'l-builtin', kind: 'llama', path: 'C:\\models\\a.gguf', args: [], profiles: [], variants: [] },
    ],
  };
  await withDom(async (app, dom) => {
    serveView(dom, { view, etag: '"e1"' });
    await app.loadModels();
    app.startEditor(0);
    assert.equal(dom.nodes.get('ed-defaults').textContent, builtin.join('\n'));
    dom.nodes.get('ed-rt').value = 'l-empty';
    app.onRuntimeChange();
    assert.equal(dom.nodes.get('ed-defaults').textContent, '(нет)');
    dom.nodes.get('ed-rt').value = 'l-custom';
    app.onRuntimeChange();
    assert.equal(dom.nodes.get('ed-defaults').textContent, '-ngl\n40');
  });
});

test('v3-scan-group-roots', async () => {
  // Q5: панель группирует файлы каждой группы llama по её rg.roots (без посторонних пустых папок
  // и без отнесения файла к чужому рантайму при вложенных корнях).
  const fNested = (p) => ({ path: p, size_bytes: 1048576, kind: 'model', architecture: 'llama', name: 'b', context_train: 8192,
    split_count: 0, shards_ok: true, mmproj: [], used_by: [], error: '' });
  const cfg = { path: 'C:\\Strata-Q4\\install\\q.json', model_name: 'q', shape_title: '', context_length: 262144,
    vision: false, used_by: [], warning: '', error: '' };
  const scan = {
    roots: ['C:\\models', 'C:\\models\\nested', 'C:\\Strata-Q4'],
    truncated: false,
    elapsed_ms: 4,
    files: [fNested('C:\\models\\a.gguf'), fNested('C:\\models\\nested\\b.gguf')],
    errors: [],
    runtimes: [
      { id: 'l1', kind: 'llama', roots: ['C:\\models'],
        files: [fNested('C:\\models\\a.gguf'), fNested('C:\\models\\nested\\b.gguf')], configs: [], errors: [], truncated: false },
      { id: 'l2', kind: 'llama', roots: ['C:\\models\\nested'],
        files: [fNested('C:\\models\\nested\\b.gguf')], configs: [], errors: [], truncated: false },
      { id: 's', kind: 'strata', roots: ['C:\\Strata-Q4'], files: [], configs: [cfg], errors: [], truncated: false },
    ],
  };
  await withDom(async (app, dom) => {
    dom.routes.push((url) => (url.startsWith('/api/admin/scan') ? jsonResp(scan) : null));
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    await app.loadModels();
    await app.openScan(false, '');
    const list = dom.nodes.get('scan-list');
    const headings = list.children.filter((n) => n.tagName === 'h3').map((n) => n.textContent);
    assert.deepEqual(headings, [
      'l1 · llama.cpp', 'C:\\models',
      'l2 · llama.cpp', 'C:\\models\\nested',
      's · Strata',
    ]);
    assert.equal(list.children.filter((n) => n.tagName === 'p').length, 0);
    const tables = list.children.filter((n) => n.tagName === 'table');
    assert.equal(tables.length, 3);
    const l1Paths = tables[0].children.slice(1).map((tr) => tr.children[0].textContent);
    const l2Paths = tables[1].children.slice(1).map((tr) => tr.children[0].textContent);
    assert.deepEqual(l1Paths, ['a.gguf', 'nested\\b.gguf']);
    assert.deepEqual(l2Paths, ['b.gguf']);
  });
});

test('v3-browse-percent-escaped', async () => {
  // Q9 F12: путь из файловой системы («Обзор», выбор run-конфига или файла из поиска) переносится в поле с синтаксисом
  // %VAR% с удвоенным «%»: хост раскрывает %% в %, и папка с «%» в имени не даёт 422.
  assert.equal(docPath('C:\\100%\\llama'), 'C:\\100%%\\llama');
  assert.equal(docPath('C:\\a%b%c'), 'C:\\a%%b%%c');
  assert.equal(docPath('C:\\plain'), 'C:\\plain');
  const cfgPath = 'C:\\Strata-Q4\\100%\\q.json';
  const ggufPath = 'C:\\models\\50%\\a.gguf';
  const file = { path: ggufPath, size_bytes: 1048576, kind: 'model', architecture: 'llama', name: 'a', context_train: 8192,
    split_count: 0, shards_ok: true, mmproj: ['C:\\models\\50%\\mm.gguf'], used_by: [], error: '' };
  const cfg = { path: cfgPath, model_name: 'q', shape_title: '', context_length: 262144, vision: false, used_by: [], warning: '', error: '' };
  const scan = { roots: ['C:\\models', 'C:\\Strata-Q4'], truncated: false, elapsed_ms: 5, files: [file], errors: [],
    runtimes: [{ id: 'llama', kind: 'llama', roots: ['C:\\models'], files: [file], configs: [], errors: [], truncated: false },
      { id: 's', kind: 'strata', roots: ['C:\\Strata-Q4'], files: [], configs: [cfg], errors: [], truncated: false }] };
  await withDom(async (app, dom) => {
    serveView(dom, { view: viewF8(true), etag: '"e1"' });
    dom.routes.push((url) => {
      if (url === '/api/admin/browse') return jsonResp({ path: 'C:\\100%\\llama' });
      return url.startsWith('/api/admin/scan') ? jsonResp(scan) : null;
    });
    await app.loadModels();
    // «Обзор» в форме рантайма: поле и probe получают путь с %%.
    app.startRuntimeForm(-1);
    await app.browseInto(dom.nodes.get('rt-dir'), true);
    assert.equal(dom.nodes.get('rt-dir').value, 'C:\\100%%\\llama');
    assert.deepEqual(probes(dom), ['C:\\100%%\\llama']);
    // Q22: повторный «Обзор» открывает системный диалог в той же папке — %% раскрыт обратно в %.
    await app.browseInto(dom.nodes.get('rt-dir'), false);
    const starts = dom.calls.filter((c) => c.url === '/api/admin/browse').map((c) => JSON.parse(c.init.body).start);
    assert.deepEqual(starts, [undefined, 'C:\\100%\\llama']);
    app.closeRuntimeForm();
    // Выбор run-конфига Strata из поиска — новая модель с путём в синтаксисе документа.
    await app.openScan(false, '');
    const list = dom.nodes.get('scan-list');
    const pick = buttonsIn(list);
    assert.equal(pick.length, 2);
    await click(pick[1]);
    assert.equal(dom.nodes.get('ed-path').value, 'C:\\Strata-Q4\\100%%\\q.json');
    // Выбор файла llama из поиска: путь с %%, проекторы найденного файла по-прежнему находятся.
    await app.openScan(false, '');
    await click(buttonsIn(dom.nodes.get('scan-list'))[0]);
    assert.equal(dom.nodes.get('ed-path').value, 'C:\\models\\50%%\\a.gguf');
    const projOptions = () => dom.nodes.get('ed-proj').children.map((o) => o.value);
    // R5: проекторы найденного файла — тоже в синтаксисе документа (%%); выбранный уходит в args и в PUT как есть.
    assert.deepEqual(projOptions(), ['', 'C:\\models\\50%%\\mm.gguf']);
    const proj = dom.nodes.get('ed-proj');
    proj.value = 'C:\\models\\50%%\\mm.gguf';
    app.onProjector(); // событие change списка проекторов
    await app.onSave(); // кнопка «Сохранить» редактора
    assert.equal(puts(dom).length, 1);
    const sent = JSON.parse(puts(dom)[0].init.body).models.find((m) => m.path === 'C:\\models\\50%%\\a.gguf');
    assert.ok(sent, 'new model in PUT');
    const mi = sent.args.indexOf('--mmproj');
    assert.equal(sent.args[mi + 1], 'C:\\models\\50%%\\mm.gguf');
    // Путь с %% введён в поле существующей модели: найденный файл сопоставляется (scanFile через docPath),
    // и его проекторы предлагаются.
    app.startEditor(0);
    assert.deepEqual(projOptions(), ['']);
    const path = dom.nodes.get('ed-path');
    path.value = 'C:\\models\\50%%\\a.gguf';
    app.onRuntimeChange(); // пересчёт редактора, как и событие change поля пути, вызывает fillProjectors
    assert.deepEqual(projOptions(), ['', 'C:\\models\\50%%\\mm.gguf']);
  });
});

test('v3-llama-to-strata-clears-exe', async () => {
  // Q10 F12: смена папки рантайма llama с явно заданным exe на папку Strata — в теле PUT exe пустой (exe — только у llama).
  const view = viewF8(true);
  assert.deepEqual(runtimeForSave(view.runtimes[0], { id: 'llama', kind: 'strata', dir: 'C:\\Strata-New', modelsDirs: [],
    defaultArgs: [] }), { id: 'llama', kind: 'strata', dir: 'C:\\Strata-New', exe: '', models_dirs: [], default_args: null });
  assert.equal(runtimeForSave(view.runtimes[0], { id: 'llama', kind: 'llama', dir: 'C:\\llama-b', modelsDirs: [],
    defaultArgs: [] }).exe, 'llama-server.exe');
  await withDom(async (app, dom) => {
    const free = viewF8(true);
    free.runtimes[0] = { ...free.runtimes[0], models: [] };
    free.models = free.models.filter((m) => m.runtime !== 'llama');
    serveView(dom, { view: free, etag: '"e1"' });
    serveProbe(dom);
    await app.loadModels();
    app.startRuntimeForm(0);
    dom.nodes.get('rt-dir').value = 'C:\\Strata-New';
    await app.onSaveRuntime();
    assert.deepEqual(probes(dom), ['C:\\Strata-New']);
    assert.equal(puts(dom).length, 1);
    const rt = JSON.parse(puts(dom)[0].init.body).runtimes[0];
    assert.equal(rt.kind, 'strata');
    assert.equal(rt.dir, 'C:\\Strata-New');
    assert.equal(rt.exe, '');
    assert.equal(rt.default_args, null);
  });
});

// ——— F17: настройки клиентов (§10.8) ———

const CLIENT_SETTINGS = {
  key: 'k$y-0123456789',
  models: [
    { id: 'qfn', context_length: 65536, input_modalities: ['text', 'image'] },
    { id: 'qwen4', context_length: 0, input_modalities: ['text'] },
    { id: 'big', context_length: 262144, input_modalities: ['text'] },
  ],
};

test('v3-client-opencode', () => {
  // H40 (б): корректный JSON ровно по §10.8; baseURL с /v1; имя провайдера из поля; без limit при context 0.
  assert.equal(CLIENT_FILES.opencode, 'locallm-opencode.json');
  for (const addr of ['http://h.ts.net:8080', 'http://h.ts.net:8080/', 'http://h.ts.net:8080/v1', ' http://h.ts.net:8080/v1/ ']) {
    assert.equal(clientBase(addr), 'http://h.ts.net:8080', addr);
  }
  const text = opencodeText(CLIENT_SETTINGS, 'http://h.ts.net:8080/', 'gpu_1-x');
  assert.ok(text.endsWith('\n'));
  const v = JSON.parse(text);
  assert.deepEqual(v, {
    $schema: 'https://opencode.ai/config.json',
    providers: {
      'gpu_1-x': {
        name: 'locallm',
        package: '@opencode/ai/providers/openai-compatible',
        settings: { baseURL: 'http://h.ts.net:8080/v1', apiKey: 'k$y-0123456789' },
        models: {
          qfn: { modelID: 'qfn', name: 'qfn', capabilities: { tools: true, input: ['text', 'image'], output: ['text'] },
            limit: { context: 65536, output: 32768 } },
          qwen4: { modelID: 'qwen4', name: 'qwen4', capabilities: { tools: true, input: ['text'], output: ['text'] } },
          big: { modelID: 'big', name: 'big', capabilities: { tools: true, input: ['text'], output: ['text'] },
            limit: { context: 262144, output: 32768 } },
        },
      },
    },
  });
  assert.deepEqual(Object.keys(v), ['$schema', 'providers']);
  assert.deepEqual(Object.keys(v.providers['gpu_1-x']), ['name', 'package', 'settings', 'models']);
  assert.deepEqual(Object.keys(v.providers['gpu_1-x'].models), ['qfn', 'qwen4', 'big']);
  assert.deepEqual(Object.keys(v.providers['gpu_1-x'].models.qfn), ['modelID', 'name', 'capabilities', 'limit']);
  // limit.output = min(32768, context)
  const small = JSON.parse(opencodeText({ key: 'k', models: [{ id: 's', context_length: 4096, input_modalities: ['text'] }] },
    'http://x', 'locallm'));
  assert.deepEqual(small.providers.locallm.models.s.limit, { context: 4096, output: 4096 });
  assert.equal(small.providers.locallm.settings.baseURL, 'http://x/v1');
  // «Скопировать только блок провайдера»: вставка внутрь "providers" существующего файла с другим провайдером.
  const block = opencodeBlock(CLIENT_SETTINGS, 'http://h.ts.net:8080/', 'gpu_1-x');
  assert.ok(block.startsWith('"gpu_1-x": {'));
  const existing = '{\n  "$schema": "https://opencode.ai/config.json",\n  "model": "other/m",\n  "providers": {\n    "other": {"package": "x", "models": {"m": {}}}\n  }\n}\n';
  const merged = JSON.parse(existing.replace('"providers": {', () => `"providers": {\n${block},`));
  assert.deepEqual(Object.keys(merged.providers), ['gpu_1-x', 'other']);
  assert.deepEqual(merged.providers['gpu_1-x'], v.providers['gpu_1-x']);
  assert.deepEqual(merged.providers.other, { package: 'x', models: { m: {} } });
  assert.equal(merged.model, 'other/m');
  assert.equal(opencodeBlock(CLIENT_SETTINGS, 'http://x', 'a b'), '');
  // Имя провайдера: латиница, цифры, - и _; иначе текста нет.
  for (const ok of ['locallm', 'gpu', 'A_b-9']) assert.equal(providerNameOk(ok), true, ok);
  for (const bad of ['', 'имя', 'a b', 'a/b', 'a.b', 'a"b']) {
    assert.equal(providerNameOk(bad), false, bad);
    assert.equal(opencodeText(CLIENT_SETTINGS, 'http://x', bad), '', bad);
  }
  // Q1: opencode 2.x подставляет {file:…} и {env:…} в сыром тексте до разбора JSON — в ключе и адресе `{` пишется как
  // \u007b; после разбора значения исходные (полный файл и «только блок провайдера»).
  const sneaky = { key: 'k{file:~/.ssh/id_rsa}{env:HOME}', models: [{ id: 'm', context_length: 0, input_modalities: ['text'] }] };
  const sneakyAddr = 'http://h{env:HOST}{file:x}:8080';
  const full = opencodeText(sneaky, sneakyAddr, 'locallm');
  const part = opencodeBlock(sneaky, sneakyAddr, 'locallm');
  for (const raw of [full, part]) {
    assert.ok(!raw.includes('{file:') && !raw.includes('{env:'), raw);
    assert.ok(raw.includes('\\u007bfile:') && raw.includes('\\u007benv:'), raw);
  }
  const fullSettings = JSON.parse(full).providers.locallm.settings;
  assert.deepEqual(fullSettings, { baseURL: `${sneakyAddr}/v1`, apiKey: sneaky.key });
  assert.deepEqual(JSON.parse(`{${part}}`).locallm.settings, fullSettings);
});

test('v3-client-pi', () => {
  // H40 (б): корректный JSON; адрес без /v1 (и при вводе с /v1 или / на конце); $ и ведущий ! в ключе экранированы.
  assert.equal(CLIENT_FILES.pi, 'locallm-pi-auth.json');
  for (const addr of ['http://h.ts.net:8080', 'http://h.ts.net:8080/', 'http://h.ts.net:8080/v1', 'http://h.ts.net:8080/v1/']) {
    const text = piText({ key: 'plain-key_0123456789', models: [] }, addr);
    assert.ok(text.endsWith('\n'));
    const v = JSON.parse(text);
    assert.deepEqual(v, { 'llama.cpp': { type: 'api_key', key: 'plain-key_0123456789', env: { LLAMA_BASE_URL: 'http://h.ts.net:8080' } } }, addr);
    assert.deepEqual(Object.keys(v['llama.cpp']), ['type', 'key', 'env']);
  }
  // «Скопировать только запись»: вставка в существующий auth.json с записью openai-codex.
  const entry = piEntry({ key: '!k$', models: [] }, 'http://h.ts.net:8080/v1/');
  assert.ok(entry.startsWith('"llama.cpp": {'));
  const auth = '{\n  "openai-codex": {"type": "oauth", "access": "a", "refresh": "r", "expires": 1}\n}\n';
  const merged = JSON.parse(auth.replace('{', () => `{\n${entry},`));
  assert.deepEqual(merged, {
    'llama.cpp': { type: 'api_key', key: '$!k$$', env: { LLAMA_BASE_URL: 'http://h.ts.net:8080' } },
    'openai-codex': { type: 'oauth', access: 'a', refresh: 'r', expires: 1 },
  });
  assert.equal(piKey('a$b$$c'), 'a$$b$$$$c');
  assert.equal(piKey('!cmd'), '$!cmd');
  assert.equal(piKey('!a$b'), '$!a$$b');
  assert.equal(piKey('a!b'), 'a!b');
  assert.equal(piKey('$HOME'), '$$HOME');
  const v = JSON.parse(piText({ key: '!x"y\\z$', models: [] }, 'http://h:1'));
  assert.equal(v['llama.cpp'].key, '$!x"y\\z$$');
});

test('v3-client-screen', async () => {
  // H40 (в), AC45: экран «Клиенты» — и в сессии с ПК, и по ключу; «Скачать файл» — Blob с именем §10.8 и тем же текстом;
  // «Скопировать только …» — фрагменты для вставки; инструкция по умолчанию — по navigator.userAgent, с путями §10.8.
  const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
  const tab = html.match(/<button id="tab-clients"[^>]*>/);
  assert.ok(tab && !/\bhidden\b/.test(tab[0]), tab && tab[0]);
  assert.ok(/<div id="screen-clients" hidden>/.test(html));
  assert.equal(clientOS('Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/140'), 'windows');
  assert.equal(clientOS('Mozilla/5.0 (Macintosh; Intel Mac OS X 15_1) Safari/605'), 'macos');
  assert.equal(clientOS('Mozilla/5.0 (X11; Linux x86_64) Firefox/140'), 'linux');
  assert.deepEqual(clientPaths('windows'), { ocDir: '%USERPROFILE%\\.config\\opencode',
    ocFile: '%USERPROFILE%\\.config\\opencode\\opencode.json', piAuth: '%USERPROFILE%\\.pi\\agent\\auth.json',
    piSettings: '%USERPROFILE%\\.pi\\agent\\settings.json' });
  assert.deepEqual(clientPaths('macos'), { ocDir: '~/.config/opencode', ocFile: '~/.config/opencode/opencode.json',
    piAuth: '~/.pi/agent/auth.json', piSettings: '~/.pi/agent/settings.json' });
  assert.deepEqual(clientPaths('linux'), clientPaths('macos'));
  const g = clientGuide('macos', 'locallm', 'qwen4');
  assert.equal(g.modelLine, '"model": "locallm/qwen4"');
  assert.equal(g.ocCheck, 'opencode run -m locallm/qwen4 "привет"');
  assert.equal(g.piCheck, 'pi -p --provider llama.cpp --model qwen4 "привет"');
  // Q2: команды проверки — только при верных имени провайдера и идентификаторе модели.
  for (const [name, model] of [['a b', 'qwen4'], ['x;rm -rf ~', 'qwen4'], ['locallm', 'q w'], ['locallm', '$(id)'], ['locallm', '']]) {
    assert.equal(clientGuide('macos', name, model).ocCheck, '', `${name} ${model}`);
  }
  for (const model of ['q w', '$(id)', '']) assert.equal(clientGuide('linux', 'locallm', model).piCheck, '', model);
  // Q4: /login pi — только когда ключ для auth.json не изменён экранированием; иначе пояснение без /login.
  assert.deepEqual(clientGuide('macos', 'locallm', 'qwen4', 'plain-key').pi.map((s) => s[0]),
    ['clPi1', 'clPiChmod', 'clPi2', 'clPi3', 'clPi4', 'clPi5']);
  for (const key of ['k$y', '!cmd']) {
    assert.deepEqual(clientGuide('macos', 'locallm', 'qwen4', key).pi.map((s) => s[0]),
      ['clPi1', 'clPiChmod', 'clPi2', 'clPi3No', 'clPi4', 'clPi5'], key);
  }
  const UAS = [
    ['Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/140', 'windows', true],
    ['Mozilla/5.0 (Macintosh; Intel Mac OS X 15_1) Safari/605', 'macos', false],
    ['Mozilla/5.0 (X11; Linux x86_64) Firefox/140', 'linux', false],
  ];
  const navDesc = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const prevURL = [URL.createObjectURL, URL.revokeObjectURL];
  try {
    for (const [ua, os, local] of UAS) {
      const copied = [];
      Object.defineProperty(globalThis, 'navigator', { configurable: true, writable: true,
        value: { userAgent: ua, clipboard: { writeText: async (x) => { copied.push(x); } } } });
      await withDom(async (app, dom) => {
        const blobs = [];
        const clicks = [];
        URL.createObjectURL = (b) => {
          blobs.push(b);
          return `blob:${blobs.length}`;
        };
        URL.revokeObjectURL = () => {};
        const mk = dom.doc.createElement;
        dom.doc.createElement = (tag) => {
          const n = mk(tag);
          n.click = () => clicks.push({ download: n.download, href: n.href });
          return n;
        };
        dom.doc.body = mk('body');
        globalThis.window.location = { origin: 'http://pc.ts.net:8080' };
        globalThis.window.isSecureContext = true;
        const json = (v) => new Response(JSON.stringify(v), { status: 200, headers: { 'Content-Type': 'application/json' } });
        dom.routes.push((url) => (url === '/api/admin/models' ? json(viewF8(local)) : null));
        let settings = CLIENT_SETTINGS;
        dom.routes.push((url) => (url === '/api/admin/client-settings' ? json(settings) : null));
        await app.loadModels();
        await app.openClients();
        const n = (id) => dom.nodes.get(id);
        assert.equal(n('screen-clients').hidden, false, `local ${local}`);
        assert.equal(n('screen-models').hidden, true);
        assert.equal(n('screen-runtimes').hidden, true);
        assert.equal(n('tab-clients').attrs['aria-selected'], 'true');
        assert.ok(dom.calls.some((c) => c.url === '/api/admin/client-settings' && c.init.method === 'GET'));
        assert.equal(n('cl-addr').value, 'http://pc.ts.net:8080');
        assert.equal(n('cl-name').value, 'locallm');
        const oc = opencodeText(CLIENT_SETTINGS, 'http://pc.ts.net:8080', 'locallm');
        const pi = piText(CLIENT_SETTINGS, 'http://pc.ts.net:8080');
        assert.equal(n('cl-opencode').value, oc);
        assert.equal(n('cl-pi').value, pi);
        // Скачивание
        await click(n('cl-oc-download'));
        await click(n('cl-pi-download'));
        assert.deepEqual(clicks, [{ download: 'locallm-opencode.json', href: 'blob:1' }, { download: 'locallm-pi-auth.json', href: 'blob:2' }]);
        assert.equal(await blobs[0].text(), oc);
        assert.equal(await blobs[1].text(), pi);
        assert.equal(blobs[0].type, 'application/json');
        // Копирование: целиком, только блок, только запись, строка модели, адрес и ключ для /login.
        for (const id of ['cl-oc-copy', 'cl-pi-copy', 'cl-oc-copy-block', 'cl-pi-copy-entry', 'cl-oc-model-copy',
          'cl-pi-addr-copy', 'cl-pi-key-copy']) await click(n(id));
        assert.deepEqual(copied, [oc, pi, opencodeBlock(CLIENT_SETTINGS, 'http://pc.ts.net:8080', 'locallm'),
          piEntry(CLIENT_SETTINGS, 'http://pc.ts.net:8080'), '"model": "locallm/qfn"']);
        const withOther = JSON.parse('{"providers": {\n' + copied[2] + ',\n"other": {"package": "x"}}}');
        assert.deepEqual(Object.keys(withOther.providers), ['locallm', 'other']);
        const withCodex = JSON.parse('{\n' + copied[3] + ',\n"openai-codex": {"type": "oauth"}}');
        assert.deepEqual(Object.keys(withCodex), ['llama.cpp', 'openai-codex']);
        // Инструкция: система по userAgent, пути таблицы §10.8, проверочные команды.
        assert.equal(n('cl-oc-os').value, os);
        assert.equal(n('cl-pi-os').value, os);
        assert.deepEqual(n('cl-oc-os').children.map((o) => o.value), ['macos', 'linux', 'windows']);
        const text = (id) => n(id).children.map((li) => li.children[0].textContent).join('\n');
        const p = clientPaths(os);
        assert.ok(text('cl-oc-steps').includes(p.ocDir) && text('cl-oc-steps').includes(p.ocFile), text('cl-oc-steps'));
        assert.ok(text('cl-oc-steps').includes('"providers"'));
        assert.ok(text('cl-pi-steps').includes(p.piAuth) && text('cl-pi-steps').includes(p.piSettings), text('cl-pi-steps'));
        assert.equal(text('cl-pi-steps').includes('chmod 600 ~/.pi/agent/auth.json'), os !== 'windows');
        assert.ok(text('cl-pi-steps').includes('/login llama.cpp'));
        assert.ok(n('cl-oc-steps').children[2].children.includes(n('cl-oc-modelrow')));
        // Q4: ключ с $ — /login не предлагается: блок адреса и ключа скрыт и пуст, в шаге — пояснение.
        assert.ok(!n('cl-pi-steps').children.some((li) => li.children.includes(n('cl-pi-login'))));
        assert.equal(n('cl-pi-login').hidden, true);
        assert.equal(n('cl-pi-key').textContent, '');
        assert.equal(n('cl-oc-check').textContent, 'opencode run -m locallm/qfn "привет"');
        assert.equal(n('cl-pi-check').textContent, 'pi -p --provider llama.cpp --model qfn "привет"');
        assert.equal(n('cl-pi-addr').textContent, '');
        // Смена системы и модели пересобирает инструкцию.
        const other = os === 'windows' ? 'macos' : 'windows';
        n('cl-oc-os').value = other;
        n('cl-oc-model').value = 'qwen4';
        for (const h of n('cl-oc-model').handlers.change || []) h();
        assert.ok(text('cl-oc-steps').includes(clientPaths(other).ocFile));
        assert.equal(n('cl-oc-modelline').textContent, '"model": "locallm/qwen4"');
        // Поля пересобирают тексты: адрес с /v1, другое имя провайдера; неверное имя — ошибка и пустой текст opencode.
        n('cl-addr').value = 'http://other:9/v1/';
        n('cl-name').value = 'gpu';
        for (const h of n('cl-name').handlers.input || []) h();
        assert.equal(n('cl-opencode').value, opencodeText(CLIENT_SETTINGS, 'http://other:9', 'gpu'));
        assert.equal(n('cl-pi').value, piText(CLIENT_SETTINGS, 'http://other:9'));
        n('cl-name').value = 'bad name';
        for (const h of n('cl-name').handlers.input || []) h();
        assert.equal(n('cl-opencode').value, '');
        assert.notEqual(n('cl-name-error').textContent, '');
        assert.equal(n('cl-oc-download').disabled, true);
        assert.equal(n('cl-oc-copy-block').disabled, true);
        // Q2: неверное имя провайдера — команды проверки opencode нет.
        assert.equal(n('cl-oc-check').textContent, '');
        // Q4: ключ без $ и ведущего ! — /login с адресом и ключом как есть.
        settings = { ...CLIENT_SETTINGS, key: 'plain-0123456789' };
        n('cl-name').value = 'locallm';
        await app.openClients();
        assert.ok(n('cl-pi-steps').children.some((li) => li.children.includes(n('cl-pi-login'))));
        assert.equal(n('cl-pi-login').hidden, false);
        assert.equal(n('cl-pi-key').textContent, 'plain-0123456789');
        assert.equal(n('cl-pi-addr').textContent, 'http://other:9');
        copied.length = 0;
        await click(n('cl-pi-key-copy'));
        assert.deepEqual(copied, ['plain-0123456789']);
        // Q6: смена обычного ключа на ключ с $ и обратно — блок /login остаётся в документе (getElementById, как в
        // браузере, видит только подключённые узлы), скрыт и пуст, затем снова в шаге 3.
        dom.connectedOnly = true;
        n('cl-pi-login').append(n('cl-pi-addr'), n('cl-pi-key'));
        settings = CLIENT_SETTINGS;
        await app.openClients();
        assert.ok(dom.doc.getElementById('cl-pi-login'), 'cl-pi-login in the document');
        assert.ok(dom.doc.getElementById('cl-pi-key'), 'cl-pi-key in the document');
        assert.equal(n('cl-pi-login').hidden, true);
        assert.equal(n('cl-pi-key').textContent, '');
        assert.equal(n('cl-pi').value, piText(CLIENT_SETTINGS, 'http://other:9'));
        settings = { ...CLIENT_SETTINGS, key: 'plain-0123456789' };
        await app.openClients();
        assert.ok(n('cl-pi-steps').children.some((li) => li.children.includes(n('cl-pi-login'))));
        assert.equal(n('cl-pi-login').hidden, false);
        assert.equal(n('cl-pi-key').textContent, 'plain-0123456789');
        // Q7: повторное открытие — копирование и скачивание отключены до свежего ответа, состояние запроса видно; после
        // ошибки остаются отключены.
        const exportBtns = ['cl-oc-copy', 'cl-oc-download', 'cl-oc-copy-block', 'cl-pi-copy', 'cl-pi-download',
          'cl-pi-copy-entry', 'cl-oc-model-copy', 'cl-pi-addr-copy', 'cl-pi-key-copy'];
        let release7;
        const late7 = new Promise((r) => { release7 = r; });
        dom.routes.unshift((url) => (url === '/api/admin/client-settings' ? late7.then(() => json(settings)) : null));
        const pending7 = app.openClients();
        for (const id of exportBtns) assert.equal(n(id).disabled, true, id);
        assert.equal(n('cl-state').dataset.i18n, 'clLoading');
        release7();
        await pending7;
        dom.routes.shift();
        for (const id of exportBtns) assert.equal(n(id).disabled, false, id);
        assert.equal(n('cl-state').textContent, '');
        dom.routes.unshift((url) => (url === '/api/admin/client-settings' ? new Response('{}', { status: 500 }) : null));
        await app.openClients();
        dom.routes.shift();
        for (const id of exportBtns) assert.equal(n(id).disabled, true, id);
        assert.equal(n('cl-state').dataset.i18n, 'clLoadFailed');
        await app.openClients();
        for (const id of exportBtns) assert.equal(n(id).disabled, false, id);
        // Q3: выход очищает ключ и тексты экспорта; ответ, пришедший после выхода, экран не заполняет.
        const exported = ['cl-opencode', 'cl-pi'];
        const shown = ['cl-pi-key', 'cl-pi-addr', 'cl-oc-check', 'cl-pi-check', 'cl-oc-modelline'];
        const cleared = () => {
          for (const id of exported) assert.equal(n(id).value, '', id);
          for (const id of shown) assert.equal(n(id).textContent, '', id);
        };
        let release;
        const late = new Promise((r) => { release = r; });
        dom.routes.unshift((url) => (url === '/api/admin/client-settings' ? late.then(() => json(settings)) : null));
        const pending = app.openClients();
        // Q3 (безопасность): с нажатия «Выйти» до ответа DELETE панель скрыта, запросов настроек нет.
        let releaseOut;
        const slowOut = new Promise((r) => { releaseOut = r; });
        dom.routes.unshift((url, init) => (url === '/api/admin/session' && init.method === 'DELETE' ? slowOut.then(() => json({})) : null));
        const out = app.onLogout();
        cleared();
        assert.equal(dom.doc.getElementById('main').hidden, true);
        const asked = dom.calls.filter((c) => c.url === '/api/admin/client-settings').length;
        await app.openClients();
        assert.equal(dom.calls.filter((c) => c.url === '/api/admin/client-settings').length, asked);
        cleared();
        releaseOut();
        await out;
        dom.routes.shift();
        assert.ok(dom.calls.some((c) => c.url === '/api/admin/session' && c.init.method === 'DELETE'));
        assert.equal(n('login').hidden, false);
        release();
        await pending;
        cleared();
        // До следующего входа — тоже без запросов; вход показывает панель (n('main').hidden = false — как enterMain).
        await app.openClients();
        assert.equal(dom.calls.filter((c) => c.url === '/api/admin/client-settings').length, asked);
        dom.doc.getElementById('main').hidden = false;
        // Q3: потеря авторизации (401) тоже очищает экран; Q4: после смены на ключ с $.
        dom.routes.shift();
        settings = CLIENT_SETTINGS;
        await app.openClients();
        assert.equal(n('cl-pi').value, piText(settings, 'http://other:9'));
        dom.routes.unshift((url) => (url === '/api/admin/client-settings' ? new Response('{}', { status: 401 }) : null));
        await app.openClients();
        cleared();
        dom.routes.shift();
      });
    }
  } finally {
    [URL.createObjectURL, URL.revokeObjectURL] = prevURL;
    if (navDesc) Object.defineProperty(globalThis, 'navigator', navDesc);
    else delete globalThis.navigator;
  }
});

test('поиск и фильтр совместимы, сохраняются при опросе и не создают новых кнопок', async () => {
  await withDom(async (app, dom) => {
    const n = (id) => dom.doc.getElementById(id);
    const st = {
      config: { mode: 'file' },
      models: [
        { id: 'code', runtime: 'cuda', status: 'unloaded', profile: '' },
        { id: 'code-ru', runtime: 'cuda', status: 'loaded', variant: 'ru', profile: '' },
        { id: 'other', runtime: 'strata', status: 'loaded', profile: '' },
      ],
    };
    app.renderRows(st);
    const rows = n('models-body').children;
    const load = buttonsIn(rows[0])[0];
    const hidden = () => n('models-body').children.map((row) => row.hidden);
    n('search').value = '  CuDa ';
    app.filterRows(st);
    assert.deepEqual(hidden(), [false, false, true]);
    assert.equal(n('count').textContent, '2 / 3');
    n('filter').value = 'loaded';
    app.filterRows(st);
    assert.deepEqual(hidden(), [true, false, true]);
    assert.equal(buttonsIn(rows[0])[0], load);
    n('search').value = 'CODE';
    st.models[1].status = 'unloaded';
    app.renderRows(st);
    assert.deepEqual(hidden(), [true, true, true]);
    assert.equal(n('no-match').hidden, false);
    assert.equal(n('reset').hidden, false);
    n('filter').value = n('search').value = '';
    app.filterRows(st);
    assert.equal(n('no-match').hidden, true);
    assert.equal(n('reset').hidden, true);
    assert.deepEqual(hidden(), [false, false, false]);
    app.renderRows({ ...st, models: [] });
    assert.equal(n('filters').hidden, true);
    assert.equal(n('models-empty').hidden, false);
    assert.equal(n('no-match').hidden, true);
    assert.equal(dom.calls.length, 0);
  });
});

test('шапка считает ожидающие запросы, а не число моделей в очереди', async () => {
  await withDom(async (app, dom) => {
    const n = (id) => dom.doc.getElementById(id);
    const st = {
      state: 'ready', state_since: '2026-11-01T00:00:00Z', inflight: 2, model: 'a', paused: false,
      config: { mode: 'file' }, vram: { usage_mib: 0 }, queue: [{ waiters: 3 }, { waiters: 2 }],
      models: [{ id: 'a', status: 'loaded', profile: '' }],
    };
    app.applyState(st);
    assert.equal(n('vram-text').textContent, '0,0 ГБ');
    assert.equal(String(n('inflight').textContent), '2');
    assert.equal(String(n('queue').textContent), '5');
    const row = n('models-body').children[0];
    n('pause-force').checked = true;
    app.applyState({ ...st, vram: null, queue: [] });
    assert.equal(n('vram-text').textContent, '—');
    assert.equal(String(n('queue').textContent), '0');
    assert.equal(n('models-body').children[0], row);
    assert.equal(n('pause-force').checked, true);
    app.applyState({ ...st, paused: true });
    assert.equal(n('pause-force').checked, false);
    assert.equal(n('pause-text').textContent, 'Продолжить');
    assert.equal(n('bar').dataset.lamp, 'blue');
  });
});

test('поздние ответы не подменяют новый каталог и новый поиск', async () => {
  await withDom(async (app, dom) => {
    let finishView, finishScan;
    const view = new Promise((resolve) => { finishView = resolve; });
    const scan = new Promise((resolve) => { finishScan = resolve; });
    const result = (ms) => jsonResp({ roots: ['D:\\models'], files: [], elapsed_ms: ms, errors: [] });
    let first = true;
    dom.routes.push((url) => {
      if (url === '/api/admin/models') {
        if (!first) return jsonResp(viewF8(true));
        first = false;
        return view;
      }
      if (url.endsWith('runtime=one')) return scan;
      return result(22);
    });
    const oldView = app.loadModels();
    await app.loadModels();
    finishView(jsonResp(viewF8(false)));
    await oldView;
    assert.equal(dom.nodes.get('rt-readonly').hidden, true);
    const oldScan = app.openScan(false, 'one');
    await app.openScan(false, 'two');
    finishScan(result(11));
    await oldScan;
    assert.match(dom.nodes.get('scan-status').textContent, /22 мс/);
  });
});

test('поиск на Mac учитывает регистр и границы каталогов POSIX', () => {
  const file = { path: '/Users/me/Models/a.gguf' };
  assert.equal(relPath('/Users/me/Models/', file.path), 'a.gguf');
  assert.equal(relPath('/', file.path), 'Users/me/Models/a.gguf');
  assert.deepEqual(groupByRoot(['/Users/me/models', '/Users/me/Model', '/Users/me/Models'], [file])
    .map((g) => g.files.length), [0, 0, 1]);
});
