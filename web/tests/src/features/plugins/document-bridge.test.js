import assert from 'node:assert/strict';
import { test } from 'vitest';
import script from '../../../../../internal/httpserver/plugin-bridge.js?raw';
import scriptURL from '../../../../../internal/httpserver/plugin-bridge.js?url';
import { once } from 'node:events';
import { setTimeout, clearTimeout } from 'node:timers';
import { MessageChannel } from 'node:worker_threads';
import { runInNewContext } from 'node:vm';

const scriptFilename = decodeURIComponent(scriptURL.replace(/^\/@fs/, ''));
const origin = 'http://127.0.0.1:8080';
const documentPath = '/api/plugins/fixture/views/main/custom';
const challenge = '00000000-0000-4000-8000-000000000001';
const documentToken = '00000000-0000-4000-8000-000000000002';

function documentBridge(t, { timers = { setTimeout, clearTimeout }, onStyle = () => {} } = {}) {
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
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    addEventListener: (name, callback) => listeners.set(name, callback),
    removeEventListener: (name) => listeners.delete(name),
  };
  runInNewContext(
    script,
    {
      window: browser,
      document: {
        currentScript: { dataset: { piped: JSON.stringify({ origin, document: documentPath }) } },
        documentElement: { style: { setProperty: onStyle } },
      },
    },
    { filename: scriptFilename },
  );
  t.onTestFinished(() => {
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
    get receive() {
      return channel.port1.onmessage;
    },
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
  const styles = [];
  const fixture = documentBridge(t, { onStyle: (...args) => styles.push(args) });
  await fixture.initialize();
  const queuedMessage = fixture.receive;
  const request = once(fixture.port, 'message');
  const result = fixture.browser.PipedPlugin.invoke('echo', { value: 'draft' });
  assert.equal((await request)[0].action, 'echo');
  const rejected = assert.rejects(result, /Plugin document closed/);
  fixture.listeners.get('pagehide')();
  await rejected;
  queuedMessage({ data: { type: 'piped-plugin-init', theme: { '--color-accent': '#ff0000' } } });
  assert.deepEqual(styles, []);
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

test('plugin initialization applies only string color tokens to the isolated document', async (t) => {
  const styles = [];
  const fixture = documentBridge(t, { onStyle: (...args) => styles.push(args) });
  fixture.connect();
  fixture.port.postMessage({
    type: 'piped-plugin-init',
    theme: {
      '--color-accent': '#123456',
      '--color-invalid': 123,
      'background-image': 'url(unsafe)',
    },
  });
  await fixture.browser.PipedPlugin.ready;
  assert.deepEqual(styles, [['--color-accent', '#123456']]);
});

test('plugin SDK bounds pending requests and releases slots after timeout, denial, or success', async (t) => {
  const timers = new Map();
  let nextID = 0;
  const fixture = documentBridge(t, {
    timers: {
      setTimeout(callback, delay) {
        assert.equal(delay, 10000);
        timers.set(++nextID, callback);
        return nextID;
      },
      clearTimeout(id) {
        timers.delete(id);
      },
    },
  });
  await fixture.initialize();
  const results = [];
  const requests = [];
  for (let i = 0; i < 4; i++) {
    const received = once(fixture.port, 'message');
    results.push(
      fixture.browser.PipedPlugin.invoke('echo', { index: i }).then(
        (value) => ({ value }),
        (error) => ({ error }),
      ),
    );
    requests.push((await received)[0]);
  }
  await assert.rejects(fixture.browser.PipedPlugin.invoke('echo', {}), /Too many pending/);
  assert.equal(timers.size, 4);
  fixture.port.postMessage({ id: 999, data: 'unsolicited' });
  [...timers.values()][0]();
  assert.match((await results[0]).error.message, /timed out/);
  fixture.port.postMessage({ id: requests[1].id, error: 'Action denied.' });
  assert.equal((await results[1]).error.message, 'Action denied.');
  for (let i = 2; i < 4; i++) {
    fixture.port.postMessage({ id: requests[i].id, data: { index: i } });
    assert.deepEqual((await results[i]).value, { index: i });
  }
  const received = once(fixture.port, 'message');
  const retry = fixture.browser.PipedPlugin.invoke('echo', {});
  const request = (await received)[0];
  fixture.port.postMessage({ id: request.id, data: 'available again' });
  assert.equal(await retry, 'available again');
});
