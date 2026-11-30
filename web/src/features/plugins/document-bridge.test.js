import assert from 'node:assert/strict';
import test from 'node:test';
import { readFile } from 'node:fs/promises';
import { once } from 'node:events';
import { setTimeout, clearTimeout } from 'node:timers';
import { MessageChannel } from 'node:worker_threads';
import { runInNewContext } from 'node:vm';

const script = await readFile(
  new URL('../../../../internal/httpserver/plugin-bridge.js', import.meta.url),
  'utf8',
);
const origin = 'http://127.0.0.1:8080';
const documentPath = '/api/plugins/fixture/views/main/custom';
const challenge = '00000000-0000-4000-8000-000000000001';
const documentToken = '00000000-0000-4000-8000-000000000002';

function documentBridge(t) {
  const listeners = new Map();
  const messages = [];
  let channel;
  const parent = { postMessage: (...args) => messages.push(args) };
  const browser = {
    parent,
    location: { hash: `#${documentToken}` },
    MessageChannel: class extends MessageChannel {
      constructor() {
        super();
        channel = this;
      }
    },
    setTimeout,
    clearTimeout,
    addEventListener: (name, callback) => listeners.set(name, callback),
    removeEventListener: (name) => listeners.delete(name),
  };
  runInNewContext(script, {
    window: browser,
    document: {
      currentScript: { dataset: { piped: JSON.stringify({ origin, document: documentPath }) } },
      documentElement: { style: { setProperty() {} } },
    },
  });
  t.after(() => {
    listeners.get('pagehide')?.();
    channel.port1.close();
    channel.port2.close();
  });
  return {
    browser,
    parent,
    messages,
    listeners,
    port: channel.port2,
    connect(overrides = {}) {
      listeners.get('message')?.({
        source: parent,
        origin,
        data: { type: 'piped-plugin-connect', challenge },
        ports: [],
        ...overrides,
      });
    },
    async initialize() {
      this.connect();
      channel.port2.postMessage({ type: 'piped-plugin-init', theme: {} });
      await browser.PipedPlugin.ready;
    },
  };
}

test('document SDK offers its own port only to the configured parent origin and echoes document identity', async (t) => {
  const fixture = documentBridge(t);
  fixture.connect({ source: {} });
  fixture.connect({ origin: 'https://untrusted.example' });
  fixture.connect({ ports: [{}] });
  fixture.connect({ data: { type: 'piped-plugin-connect', challenge: 'bad' } });
  assert.equal(fixture.messages.length, 0);
  await fixture.initialize();
  assert.equal(fixture.messages.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(fixture.messages[0][0])), {
    type: 'piped-plugin-ready',
    challenge,
    document: documentPath,
    token: documentToken,
  });
  assert.equal(fixture.messages[0][1], origin);
  assert.equal(fixture.messages[0][2][0], fixture.port);
  assert.equal(fixture.listeners.has('message'), false);
  const dirty = once(fixture.port, 'message');
  await fixture.browser.PipedPlugin.setDirty(true);
  assert.deepEqual((await dirty)[0], { type: 'dirty', dirty: true });
});

test('pagehide rejects pending work and a retained SDK cannot invoke after document replacement', async (t) => {
  const fixture = documentBridge(t);
  await fixture.initialize();
  const request = once(fixture.port, 'message');
  const result = fixture.browser.PipedPlugin.invoke('echo', { value: 'draft' });
  assert.equal((await request)[0].action, 'echo');
  const rejected = assert.rejects(result, /Plugin document closed/);
  fixture.listeners.get('pagehide')();
  await rejected;
  await assert.rejects(fixture.browser.PipedPlugin.invoke('echo', {}), /Plugin document closed/);
  await assert.rejects(fixture.browser.PipedPlugin.setDirty(true), /Plugin document closed/);
  fixture.listeners.get('pageshow')({ persisted: true });
  assert.equal(fixture.messages[1][0].type, 'piped-plugin-restore');
  assert.equal(fixture.messages[1][0].document, documentPath);
  assert.equal(fixture.messages[1][0].token, documentToken);
  assert.equal(fixture.messages[1][1], origin);
  assert.equal(fixture.messages[1][2], undefined);
});

test('uncloneable inputs release pending request slots instead of disabling the SDK', async (t) => {
  const fixture = documentBridge(t);
  await fixture.initialize();
  for (let attempt = 0; attempt < 5; attempt++) {
    await assert.rejects(fixture.browser.PipedPlugin.invoke('echo', { value: () => {} }), {
      name: 'DataCloneError',
    });
  }
  const request = once(fixture.port, 'message');
  const result = fixture.browser.PipedPlugin.invoke('echo', { value: 'valid' });
  const data = (await request)[0];
  fixture.port.postMessage({ id: data.id, data: { value: 'valid' } });
  assert.equal((await result).value, 'valid');
});
