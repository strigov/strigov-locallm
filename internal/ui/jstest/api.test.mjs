import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ApiError, TOKEN_KEY, createApi } from '../static/api.js';

function memoryStorage() {
  const m = new Map();
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => { m.set(k, String(v)); },
    removeItem: (k) => { m.delete(k); },
  };
}

// fakeFetch — ответы по очереди (Error — отказ сети); calls — [{url, init}].
function fakeFetch(...responses) {
  const calls = [];
  const fn = async (url, init) => {
    calls.push({ url, init });
    const r = responses.shift();
    if (r instanceof Error) throw r;
    return r;
  };
  fn.calls = calls;
  return fn;
}

const json = (status, body, headers = {}) => new Response(JSON.stringify(body),
  { status, headers: { 'Content-Type': 'application/json', ...headers } });
const apiErr = (status, code) => json(status, { error: { message: 'no', type: 'authentication_error', code } });

test('вход без Authorization сохраняет токен', async () => {
  const storage = memoryStorage();
  storage.setItem(TOKEN_KEY, 'old');
  const f = fakeFetch(json(200, { token: 'tok', expires_at: '2026-11-16T00:00:00Z' }));
  const api = createApi(f, storage);
  const data = await api.login({ otp: 'code' });
  assert.equal(data.token, 'tok');
  assert.equal(storage.getItem(TOKEN_KEY), 'tok');
  assert.equal(api.token(), 'tok');
  const { url, init } = f.calls[0];
  assert.equal(url, '/api/admin/session');
  assert.equal(init.method, 'POST');
  assert.equal(init.headers.Authorization, undefined);
  assert.equal(init.headers['Content-Type'], 'application/json');
  assert.deepEqual(JSON.parse(init.body), { otp: 'code' });
  assert.equal(init.credentials, 'omit');
  assert.equal(init.cache, 'no-store');
});

test('запросы несут Bearer', async () => {
  const storage = memoryStorage();
  storage.setItem(TOKEN_KEY, 'tok');
  const f = fakeFetch(json(200, { state: 'empty' }));
  const api = createApi(f, storage);
  assert.deepEqual(await api.state(), { state: 'empty' });
  assert.equal(f.calls[0].url, '/api/admin/state');
  assert.equal(f.calls[0].init.method, 'GET');
  assert.equal(f.calls[0].init.headers.Authorization, 'Bearer tok');
  assert.equal(f.calls[0].init.body, undefined);
});

test('ошибка — ApiError с кодом и доп. полями; PUT несёт If-Match', async () => {
  const f = fakeFetch(json(412, { error: { message: 'changed', type: 'invalid_request_error',
    code: 'config_changed_on_disk', etag: '"e2"' } }));
  const api = createApi(f, memoryStorage());
  await assert.rejects(api.putModels({ models: [] }, '"e1"'), (err) => {
    assert.ok(err instanceof ApiError);
    assert.equal(err.status, 412);
    assert.equal(err.code, 'config_changed_on_disk');
    assert.equal(err.message, 'changed');
    assert.equal(err.detail.etag, '"e2"');
    return true;
  });
  assert.equal(f.calls[0].init.method, 'PUT');
  assert.equal(f.calls[0].url, '/api/admin/models');
  assert.equal(f.calls[0].init.headers['If-Match'], '"e1"');
  assert.deepEqual(JSON.parse(f.calls[0].init.body), { models: [] });
});

test('422: details доступны в err.detail', async () => {
  const f = fakeFetch(json(422, { error: { message: 'invalid', type: 'invalid_request_error', code: 'config_invalid',
    details: [{ field: 'models[0].id', message: 'bad name' }] } }));
  await assert.rejects(createApi(f, memoryStorage()).putModels({ models: [] }, '"e"'), (err) => {
    assert.deepEqual(err.detail.details, [{ field: 'models[0].id', message: 'bad name' }]);
    return true;
  });
});

test('нет связи — статус 0; тело не JSON — код пустой', async () => {
  const api = createApi(fakeFetch(new TypeError('fetch failed'), new Response('oops', { status: 502 })), memoryStorage());
  await assert.rejects(api.state(), (err) => err instanceof ApiError && err.status === 0 && err.code === 'network_error');
  await assert.rejects(api.state(), (err) => err.status === 502 && err.code === '' && err.message === 'HTTP 502');
});

test('models отдаёт вид и ETag', async () => {
  const api = createApi(fakeFetch(json(200, { mode: 'file', models: [] }, { ETag: '"abc"' })), memoryStorage());
  const r = await api.models();
  assert.equal(r.etag, '"abc"');
  assert.equal(r.data.mode, 'file');
});

test('reload и migrate шлют пустой объект', async () => {
  const f = fakeFetch(json(200, { etag: '"x"', restart_required: [], warnings: [] }, { ETag: '"x"' }),
    json(200, { models_file: 'C:\\m\\models.yaml', backup: 'C:\\m\\locallm.yaml.bak' }));
  const api = createApi(f, memoryStorage());
  assert.equal((await api.reload()).data.etag, '"x"');
  assert.equal((await api.migrate()).backup, 'C:\\m\\locallm.yaml.bak');
  assert.deepEqual(f.calls.map((c) => [c.init.method, c.url, c.init.body]),
    [['POST', '/api/admin/models/reload', '{}'], ['POST', '/api/admin/models/migrate', '{}']]);
});

test('журнал — текст, имя модели экранируется', async () => {
  const f = fakeFetch(new Response('line 1\nline 2\n', { status: 200, headers: { 'Content-Type': 'text/plain; charset=utf-8' } }));
  const api = createApi(f, memoryStorage());
  assert.equal(await api.logs('a b&c'), 'line 1\nline 2\n');
  assert.equal(f.calls[0].url, '/api/admin/logs?model=a%20b%26c&tail=200');
});

test('выход стирает токен, даже если хост отказал', async () => {
  const storage = memoryStorage();
  storage.setItem(TOKEN_KEY, 'tok');
  const f = fakeFetch(new Response(null, { status: 204 }));
  await createApi(f, storage).logout();
  assert.equal(storage.getItem(TOKEN_KEY), null);
  assert.equal(f.calls[0].init.method, 'DELETE');
  assert.equal(f.calls[0].url, '/api/admin/session');
  storage.setItem(TOKEN_KEY, 'tok2');
  await assert.rejects(createApi(fakeFetch(apiErr(401, 'invalid_admin_credentials')), storage).logout(),
    (err) => err.status === 401);
  assert.equal(storage.getItem(TOKEN_KEY), null);
});

test('401 на любом запросе стирает токен', async () => {
  const storage = memoryStorage();
  storage.setItem(TOKEN_KEY, 'tok');
  const api = createApi(fakeFetch(apiErr(401, 'invalid_admin_credentials')), storage);
  await assert.rejects(api.state(), (err) => err.status === 401 && err.code === 'invalid_admin_credentials');
  assert.equal(storage.getItem(TOKEN_KEY), null);
  assert.equal(api.token(), '');
});

test('поздний 401 и завершение выхода не стирают токен новой сессии', async () => {
  for (const method of ['state', 'logout']) {
    let finish;
    const pending = new Promise((resolve) => { finish = resolve; });
    const api = createApi(fakeFetch(pending, json(200, { token: 'new' })), memoryStorage());
    api.setToken('old');
    const old = api[method]();
    await api.login({ admin_key: 'k' });
    if (method === 'state') {
      finish(apiErr(401, 'invalid_admin_credentials'));
      await assert.rejects(old, { status: 401 });
    } else {
      finish(new Response(null, { status: 204 }));
      await old;
    }
    assert.equal(api.token(), 'new', method);
  }
});

test('зависший опрос обрывается по таймауту и следующий запрос проходит', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  for (const atHeaders of [true, false]) {
    let calls = 0;
    const api = createApi(async (_, { signal }) => {
      if (++calls > 1) return json(200, { state: 'ready' });
      const stalled = new Promise((_, reject) => signal.addEventListener('abort', () => reject(signal.reason)));
      return atHeaders ? stalled : { ok: true, headers: new Headers(), json: () => stalled };
    }, null);
    api.setToken('tok');
    const first = api.state();
    await Promise.resolve();
    t.mock.timers.tick(10000);
    await assert.rejects(first, { status: 0, code: 'network_error' });
    assert.equal(api.token(), 'tok');
    assert.deepEqual(await api.state(), { state: 'ready' });
  }
});

test('хранилище с ошибками — токен в памяти', async () => {
  const broken = {
    getItem() { throw new Error('denied'); },
    setItem() { throw new Error('denied'); },
    removeItem() { throw new Error('denied'); },
  };
  const f = fakeFetch(json(200, { token: 'tok', expires_at: 'x' }), json(200, { state: 'ready' }));
  const api = createApi(f, broken);
  await api.login({ admin_key: 'k' });
  assert.equal(api.token(), 'tok');
  await api.state();
  assert.equal(f.calls[1].init.headers.Authorization, 'Bearer tok');
  const plain = createApi(fakeFetch(json(200, { token: 't2', expires_at: 'x' })), null);
  await plain.login({ admin_key: 'k' });
  assert.equal(plain.token(), 't2');
});

test('только пять команд', async () => {
  const f = fakeFetch(json(202, { accepted: true, state: 'loading' }), json(200, { paused: true, persisted: true }));
  const api = createApi(f, memoryStorage());
  assert.deepEqual(await api.command('load', { model: 'a' }), { accepted: true, state: 'loading' });
  assert.equal(f.calls[0].url, '/api/admin/load');
  assert.deepEqual(JSON.parse(f.calls[0].init.body), { model: 'a' });
  await api.command('pause');
  assert.equal(f.calls[1].url, '/api/admin/pause');
  assert.equal(f.calls[1].init.body, '{}');
  await assert.rejects(api.command('migrate'), /unknown command/);
  await assert.rejects(api.command('session'), /unknown command/);
  assert.equal(f.calls.length, 2);
});

test('v3-engine-log-path', async () => {
  // ПР10: путь журнала движка из X-Locallm-Engine-Log через decodeURIComponent, байт в байт.
  const enc = 'C%3A%5C%D0%96%D1%83%D1%80%D0%BD%D0%B0%D0%BB%D1%8B%5Cstrata-m-71.engine.log';
  const text = (body, headers = {}) => new Response(body, { status: 200,
    headers: { 'Content-Type': 'text/plain; charset=utf-8', ...headers } });
  const f = fakeFetch(text('tail 1\n', { 'X-Locallm-Engine-Log': enc }), text('tail 2\n'),
    text('tail 3\n', { 'X-Locallm-Engine-Log': '%E2%28' }), text('plain\n'));
  const api = createApi(f, memoryStorage());
  const r = await api.logInfo('strata-m');
  assert.deepEqual(Object.keys(r).sort(), ['engineLog', 'text']);
  assert.equal(r.text, 'tail 1\n');
  assert.equal(r.engineLog, 'C:\\Журналы\\strata-m-71.engine.log');
  const want = Buffer.concat([Buffer.from('433a5c', 'hex'), Buffer.from('d096d183d180d0bdd0b0d0bbd18b', 'hex'),
    Buffer.from('\\strata-m-71.engine.log', 'latin1')]);
  assert.ok(Buffer.from(r.engineLog, 'utf8').equals(want), Buffer.from(r.engineLog, 'utf8').toString('hex'));
  assert.deepEqual(await api.logInfo('llama a'), { text: 'tail 2\n', engineLog: '' });
  assert.deepEqual(await api.logInfo('strata-m'), { text: 'tail 3\n', engineLog: '' });
  assert.equal(await api.logs('strata-m'), 'plain\n'); // api.logs — строка, как раньше
  assert.deepEqual(f.calls.map((c) => [c.init.method, c.url]), [
    ['GET', '/api/admin/logs?model=strata-m&tail=200'], ['GET', '/api/admin/logs?model=llama%20a&tail=200'],
    ['GET', '/api/admin/logs?model=strata-m&tail=200'], ['GET', '/api/admin/logs?model=strata-m&tail=200']]);
});

test('v3-probe-browse-scan', async () => {
  const f = fakeFetch(json(200, { kind: 'strata' }), json(200, { path: 'C:\\Strata-Q4' }), json(200, { path: '' }),
    json(200, { roots: [], files: [], runtimes: [] }), json(200, { roots: [], files: [] }));
  const api = createApi(f, memoryStorage());
  assert.deepEqual(await api.probe('C:\\Strata-Q4'), { kind: 'strata' });
  assert.equal(await api.browse('C:\\'), 'C:\\Strata-Q4');
  assert.equal(await api.browse(''), '');
  await api.scan('s q');
  await api.scan();
  assert.deepEqual(f.calls.map((c) => [c.init.method, c.url, c.init.body]), [
    ['POST', '/api/admin/runtimes/probe', '{"dir":"C:\\\\Strata-Q4"}'],
    ['POST', '/api/admin/browse', '{"start":"C:\\\\"}'],
    ['POST', '/api/admin/browse', '{}'],
    ['GET', '/api/admin/scan?runtime=s%20q', undefined],
    ['GET', '/api/admin/scan', undefined]]);
});

test('v3-client-settings-bad-body', async () => {
  // Q5: испорченное тело успешного ответа настроек — фиксированная ошибка без текста парсера (в нём мог быть ключ).
  for (const body of ['{"key":"secret-0123456789","models":[', '{"key":"secret-0123456789"} x']) {
    const api = createApi(fakeFetch(new Response(body, { status: 200, headers: { 'Content-Type': 'application/json' } })), null);
    const err = await api.clientSettings().then(() => null, (e) => e);
    assert.ok(err instanceof ApiError, String(err));
    assert.equal(err.code, 'bad_body');
    assert.ok(!String(err.message).includes('secret') && !JSON.stringify(err.detail).includes('secret'), err.message);
  }
  // Ошибки хоста и сети — как раньше.
  const e401 = await createApi(fakeFetch(apiErr(401, 'unauthorized')), null).clientSettings().then(() => null, (e) => e);
  assert.equal(e401.status, 401);
  const e0 = await createApi(fakeFetch(new Error('down')), null).clientSettings().then(() => null, (e) => e);
  assert.equal(e0.status, 0);
});
