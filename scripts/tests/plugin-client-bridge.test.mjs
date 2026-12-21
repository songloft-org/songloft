import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext } from 'node:vm';

const source = readFileSync(new URL('../../internal/jsplugin/assets/common.js', import.meta.url), 'utf8');

function page(platform, fetchRequest = fetch, handleFlutter = () => ({ ok: true, data: 12 }), activation = {}) {
  const handlers = new Map(), timers = new Map(), sent = [];
  const element = { setAttribute() {}, getAttribute() { return 'light'; }, removeAttribute() {},
    classList: { add() {}, remove() {} }, style: { setProperty() {}, removeProperty() {} } };
  const window = { location: { search: platform === 'iframe' || platform === 'flutter' ? '' : '?songloft_host=lynx', pathname: '/', origin: 'https://example.com', href: 'https://example.com/' },
    addEventListener: (name, fn) => handlers.set(name, fn) };
  window.parent = window;
  const send = json => sent.push(JSON.parse(json));
  if (platform === 'android') window.LynxWebViewBridge = { onMessageReceived: send };
  if (platform === 'harmony') window.LynxJSBridge = { onMessageReceived: send };
  if (platform === 'ios') window.webkit = { messageHandlers: { nativeApp: { postMessage: send } } };
  if (platform === 'iframe') window.parent = { postMessage: message => sent.push(message) };
  if (platform === 'flutter') window.flutter_inappwebview = { callHandler: async (name, request) => {
    assert.equal(name, 'songloftHost'); sent.push(request); return handleFlutter(request);
  } };
  runInNewContext(source, { window,
    document: { get baseURI() { return window.location.href; }, documentElement: element, readyState: 'complete', dispatchEvent() {}, querySelectorAll: () => [], getElementById: () => null, addEventListener() {} },
    localStorage: { getItem() {}, setItem() {} }, URL, URLSearchParams, AbortController, Blob, console, crypto,
    navigator: { userActivation: activation },
    FileReader: class {
      async readAsDataURL(blob) {
        this.result = 'data:;base64,' + Buffer.from(await blob.arrayBuffer()).toString('base64');
        this.onload();
      }
    },
    CustomEvent: class { constructor(type, options) { this.type = type; this.detail = options?.detail; } },
    setTimeout: fn => { const id = timers.size + 1; timers.set(id, fn); return id; },
    clearTimeout: id => timers.delete(id), fetch: fetchRequest,
  });
  return { api: window.SongloftPlugin, location: window.location, sent, timers,
    clipboardDocumentToken: () => window.__songloftClipboardDocument,
    click: event => handlers.get('click')?.(event),
    reply: (message, from = window.parent) => handlers.get('message')({ data: message, source: from }) };
}

test('plugin API helpers send the extended budget', async () => {
  const calls = [];
  const p = page('iframe', async (url, options) => {
    calls.push([url, options]);
    return { ok: true, text: async () => '{"ok":true}' };
  });
  for (const [method, call] of [
    ['GET', p.api.apiGet],
    ['POST', p.api.apiPost],
    ['PUT', p.api.apiPut],
    ['DELETE', p.api.apiDelete],
  ]) {
    assert.equal((await call('/api/import', { source: 'fixture' })).ok, true);
    const [url, options] = calls.at(-1);
    assert.equal(url, './api/import');
    assert.equal(options.method, method);
    assert.equal(options.headers['X-Plugin-Timeout-Ms'], '300000');
  }
});

for (const platform of ['android', 'ios', 'harmony', 'iframe']) {
  test(`${platform}: real common.js sends SDK calls and correlates success and failure`, async () => {
    const p = page(platform);
    assert.equal(p.api.host.isAvailable(), true);
    const queue = p.api.player.addToQueue([1, 2]);
    const request = p.sent.at(-1);
    assert.deepEqual(JSON.parse(JSON.stringify(request.params)), { ids: [1, 2] });
    assert.equal(request.type, 'songloft-host-call');
    assert.equal(request.method, 'addToQueue');
    p.reply({ type: 'songloft-host-reply', id: request.id, ok: true, data: 'done' }, {});
    assert.equal(p.timers.size, 1, 'foreign replies must not settle pending calls');
    p.reply({ type: 'songloft-host-reply', id: request.id, ok: true, data: 'done' });
    assert.equal(await queue, 'done');
    assert.equal(p.timers.size, 0);
    const cookie = assert.rejects(p.api.getCookies('https://example.com'), /unavailable/);
    p.reply({ type: 'songloft-host-reply', id: p.sent.at(-1).id, ok: false, error: 'unavailable' });
    await cookie;
    const seen = [];
    const off = p.api.player.onStateChange(state => seen.push(state));
    p.reply({ type: 'songloft-player-state', state: { volume: 65 } });
    off();
    p.reply({ type: 'songloft-player-state', state: { volume: 42 } });
    assert.deepEqual(seen, [{ volume: 65 }]);
  });
}

test('Flutter callHandler transport continues to unwrap the existing envelope', async () => {
  const p = page('flutter');
  assert.equal(await p.api.player.getState(), 12);
  assert.equal(p.sent[0].ns, 'player');
});

test('clipboard reads require a page gesture and return only text from the native host', async () => {
  const activation = { isActive: false };
  let reply = { ok: true, data: ' https://example.com/share\n' };
  const p = page('flutter', fetch, () => reply, activation);
  assert.equal(await p.api.host.readClipboard(), null);
  assert.equal(p.sent.length, 0);
  activation.isActive = true;
  assert.equal(await p.api.host.readClipboard(), reply.data);
  assert.deepEqual(JSON.parse(JSON.stringify(p.sent[0])), { ns: 'plugin', method: 'readClipboard', params: null });
  for (reply of [{ ok: true, data: '' }, { ok: true, data: { text: 'clipboard' } }, { ok: false, error: 'unavailable' }]) {
    assert.equal(await p.api.host.readClipboard(), null);
  }
  const iframe = page('iframe', fetch, undefined, activation);
  assert.equal(await iframe.api.host.readClipboard(), null);
  assert.equal(iframe.sent.length, 0);
});

test('Lynx clipboard requests identify the sending document', async () => {
  const first = page('android', fetch, undefined, { isActive: true });
  const second = page('android', fetch, undefined, { isActive: true });
  for (const p of [first, second]) {
    const pending = p.api.host.readClipboard();
    const req = p.sent[0];
    assert.equal(req.method, 'readClipboard');
    assert.match(req.params.documentToken, /^[a-f0-9]{32}$/);
    assert.equal(req.params.documentToken, p.clipboardDocumentToken());
    p.reply({ type: 'songloft-host-reply', id: req.id, ok: true, data: null });
    assert.equal(await pending, null);
  }
  assert.notEqual(first.clipboardDocumentToken(), second.clipboardDocumentToken());
});

test('older WebViews accept only an in-progress trusted click for clipboard reads', async () => {
  const p = page('flutter', fetch, () => ({ ok: true, data: 'fixture text' }), null);
  const click = { isTrusted: false, eventPhase: 2 };
  p.click(click);
  assert.equal(await p.api.host.readClipboard(), null);
  click.isTrusted = true;
  p.click(click);
  assert.equal(await p.api.host.readClipboard(), 'fixture text');
  click.eventPhase = 0;
  assert.equal(await p.api.host.readClipboard(), null);
  assert.equal(p.sent.length, 1);
});

test('plugin file saving fetches in the plugin page and reports the system picker result', async () => {
  const bytes = new Uint8Array([0, 0xff, 0x80, 42]);
  for (const [url, origin, saved, authorization] of [
    ['./api/cover', 'https://example.com', true, 'Bearer fixture'],
    ['https://images.example.com/cover', 'https://images.example.com', false, undefined],
    ['./api/cover?access_token=signed', 'https://example.com', true, undefined],
  ]) {
    const p = page('flutter', async (url, options) => {
      assert.equal(new URL(url).origin, origin);
      assert.equal(options.credentials, 'same-origin');
      assert.equal(options.headers?.Authorization, authorization);
      return new Response(bytes, { headers: { 'Content-Disposition': 'attachment; filename=remote.png' } });
    }, request => request.method === 'getInfo'
      ? { ok: true, data: { capabilities: ['plugin.saveFile'] } }
      : { ok: true, data: saved });
    p.location.pathname = '/server/api/v1/jsplugin/fixture/';
    p.location.href = 'https://example.com' + p.location.pathname;
    p.location.search = '?access_token=fixture';
    assert.equal(await p.api.host.saveFile(url, '封面.png'), saved);
    assert.deepEqual(JSON.parse(JSON.stringify(p.sent.at(-1))), {
      ns: 'plugin', method: 'saveFile', params: { filename: '封面.png', base64: 'AP+AKg==' },
    });
  }
});

test('plugin file saving stops before export on unsupported hosts, HTTP errors and oversized streams', async () => {
  let requests = 0;
  const unsupported = page('flutter', () => { requests++; });
  await assert.rejects(unsupported.api.host.saveFile('./cover', 'cover.png'), /unavailable/);
  await assert.rejects(unsupported.api.host.saveFile('file:///cover.png', 'cover.png'), /invalid download URL/);
  await assert.rejects(unsupported.api.host.saveFile('./cover', '../cover.png'), /invalid download filename/);
  assert.equal(requests, 0);

  const oversized = new ReadableStream({ start(controller) {
    controller.enqueue(new Uint8Array(8 * 1024 * 1024));
    controller.enqueue(new Uint8Array(1));
    controller.close();
  } });
  for (const [response, error] of [[new Response('', { status: 403 }), /HTTP 403/],
    [new Response(oversized), /exceeds 8 MiB/]]) {
    const p = page('flutter', async () => response,
      () => ({ ok: true, data: { capabilities: ['plugin.saveFile'] } }));
    await assert.rejects(p.api.host.saveFile('./cover', 'cover.png'), error);
    assert.equal(p.sent.length, 1);
  }
});

test('player UI wrappers send parameterless calls through Flutter and acknowledge Lynx replies', async () => {
  const flutter = page('flutter');
  const lynx = page('iframe');

  for (const method of ['openPlayer', 'openQueue']) {
    assert.equal(await flutter.api.player[method](), undefined);
    const request = flutter.sent.at(-1);
    assert.equal(request.ns, 'player');
    assert.equal(request.method, method);
    assert.equal(request.params, null);

    const opened = lynx.api.player[method]();
    const pending = lynx.sent.at(-1);
    assert.equal(pending.ns, 'player');
    assert.equal(pending.method, method);
    assert.equal(pending.params, null);
    lynx.reply({ type: 'songloft-host-reply', id: pending.id, ok: true, data: null, acknowledge: true });
    assert.equal(await opened, undefined);
    const confirmation = lynx.sent.at(-1);
    assert.equal(confirmation.id, pending.id);
    assert.equal(confirmation.ns, 'lifecycle');
    assert.equal(confirmation.method, 'hostReplyReceived');
  }

  const rejected = assert.rejects(lynx.api.player.openPlayer(), /no current song/);
  const pending = lynx.sent.at(-1);
  lynx.reply({ type: 'songloft-host-reply', id: pending.id, ok: false, error: 'no current song' });
  await rejected;
  assert.equal(lynx.sent.at(-1), pending);
  assert.equal(lynx.timers.size, 0);
});

test('missing native transport rejects immediately and releases pending timers', async () => {
  const p = page('missing');
  await assert.rejects(p.api.host.getInfo(), /Lynx WebView bridge unavailable/);
  assert.equal(p.timers.size, 0);
});

test('injected player exposes the notification lyric methods and preserves host replies', async () => {
  const p = page('android');
  const options = { line: 'current line', inTitle: false };
  const operations = [
    ['getNotificationLyric', undefined, { available: true, active: false, line: null, inTitle: null }],
    ['setNotificationLyric', options, options],
    ['clearNotificationLyric', undefined, { cleared: true }],
  ];
  for (const [method, params, data] of operations) {
    const result = params ? p.api.player[method](params) : p.api.player[method]();
    const request = p.sent.at(-1);
    assert.equal(request.ns, 'player');
    assert.equal(request.method, method);
    assert.deepEqual(request.params ?? null, params ?? null);
    p.reply({ type: 'songloft-host-reply', id: request.id, ok: true, data });
    assert.deepEqual(await result, data);
  }
});

test('native calls time out and ignore late replies', async () => {
  const p = page('android');
  const pending = assert.rejects(p.api.player.getState(), /timeout/);
  [...p.timers.values()][0]();
  await pending;
  p.reply({ type: 'songloft-host-reply', id: p.sent[0].id, ok: true, data: 'late' });
});
