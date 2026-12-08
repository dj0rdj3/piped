import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { randomUUID } from 'node:crypto';
import { connectPluginFrame } from '../../../../src/features/plugins/frame-bridge.ts';
import { deferred, mountComponent, settle } from '../../../support/component.js';
import { routeForPath, safeReturnPath } from '../../../../src/lib/routing.ts';
import { confirmDiscardChanges } from '../../../../src/lib/unsaved-changes.ts';

const plugin = {
  enabled: true,
  sha256: 'reviewed',
  manifest: {
    id: 'fixture',
    name: 'Fixture',
    actions: ['echo'],
    views: [{ id: 'main', title: 'Main', components: [] }],
  },
};

function bridge(invoke = async () => ({ value: 'result' }), onDirty) {
  let listener;
  let sent;
  let closed = false;
  let port;
  let navigated;
  const initialToken = randomUUID();
  const frameListeners = new Map();
  const child = {
    postMessage: (...args) => {
      sent = args;
    },
  };
  function createPort() {
    const offered = {
      postMessage: (data) => {
        offered.messages.push(data);
        if (data.id) {
          offered.responses.push(data);
        }
      },
      close: () => {
        closed = true;
      },
      messages: [],
      responses: [],
    };
    port = offered;
    return offered;
  }
  const browser = {
    crypto: { randomUUID },
    addEventListener: (_name, handler) => {
      listener = handler;
    },
    removeEventListener: (_name, handler) => {
      assert.equal(handler, listener);
      listener = null;
    },
  };
  const dispose = connectPluginFrame(
    {
      contentWindow: child,
      set src(value) {
        navigated = value;
      },
      addEventListener: (name, handler) => frameListeners.set(name, handler),
      removeEventListener: (name) => frameListeners.delete(name),
    },
    plugin,
    { path: '/api/plugins/fixture/views/main/custom', token: initialToken },
    invoke,
    browser,
    onDirty,
  );
  return {
    get listener() {
      return listener;
    },
    get port() {
      return port;
    },
    get sent() {
      return sent;
    },
    get closed() {
      return closed;
    },
    get navigated() {
      return navigated;
    },
    restore: (
      source = child,
      origin = 'null',
      document = '/api/plugins/fixture/views/main/custom',
    ) =>
      listener({
        source,
        origin,
        data: { type: 'piped-plugin-restore', document, token: initialToken },
      }),
    ready(source = child, origin = 'null', overrides = {}) {
      if (!sent) {
        frameListeners.get('load')();
      }
      const offered = createPort();
      listener({
        source,
        origin,
        data: {
          type: 'piped-plugin-ready',
          challenge: sent[0].challenge,
          document: '/api/plugins/fixture/views/main/custom',
          token: navigated?.split('#')[1] || initialToken,
          ...overrides,
        },
        ports: [offered],
      });
      return offered;
    },
    load: () => frameListeners.get('load')?.(),
    get loadListener() {
      return frameListeners.get('load');
    },
    dispose,
  };
}

test('only the exact opaque frame receives a private bridge and it cannot choose arbitrary actions', async () => {
  const calls = [];
  const connection = bridge(async (...args) => {
    calls.push(args);
    return { value: '<script>text only</script>' };
  });
  connection.ready({});
  connection.ready(undefined, 'https://untrusted.example');
  assert.equal(connection.port.onmessage, undefined);
  connection.ready();
  assert.equal(connection.sent[0].type, 'piped-plugin-connect');
  assert.equal(connection.port.messages[0].type, 'piped-plugin-init');
  assert.equal(connection.sent[1], '*');
  assert.equal(connection.sent[2], undefined);
  for (const data of [
    { id: 1, action: 'undeclared', input: {} },
    { id: -1, action: 'echo', input: {} },
    { id: 2, action: 'echo', input: [] },
    { id: 3, action: 'echo', input: { value: 'x'.repeat(65537) } },
  ]) {
    await connection.port.onmessage({ data });
  }
  assert.equal(calls.length, 0);
  await connection.port.onmessage({ data: { id: 4, action: 'echo', input: { value: 'safe' } } });
  assert.equal(calls.length, 1);
  assert.equal(calls[0][0], 'echo');
  assert.deepEqual(connection.port.responses[0], {
    id: 4,
    data: { value: '<script>text only</script>' },
  });
  connection.dispose();
  assert.equal(connection.closed, true);
  assert.equal(calls[0][2].aborted, true);
  assert.equal(connection.listener, null);
});

test('frame navigation revokes the old capability and cancels its pending action', async () => {
  let calls = 0;
  let signal;
  const pending = deferred();
  const connection = bridge((_action, _input, current) => {
    calls++;
    signal = current;
    return pending.promise;
  });
  connection.ready();
  const staleHandler = connection.port.onmessage;
  const running = staleHandler({ data: { id: 1, action: 'echo', input: {} } });
  connection.load();
  assert.equal(signal.aborted, true);
  await staleHandler({ data: { id: 2, action: 'echo', input: {} } });
  assert.equal(calls, 1);
  pending.resolve({ value: 'old document result' });
  await running;
  assert.equal(connection.port.responses.length, 0);
  connection.dispose();
});

test('each loaded document needs the current challenge and the expected document path', () => {
  const connection = bridge();
  connection.load();
  const previous = connection.sent[0].challenge;
  connection.load();
  assert.notEqual(connection.sent[0].challenge, previous);
  const stale = connection.ready(undefined, undefined, { challenge: previous });
  assert.equal(stale.onmessage, undefined);
  const other = connection.ready(undefined, undefined, {
    document: '/api/plugins/another/views/main/custom',
  });
  assert.equal(other.onmessage, undefined);
  const forged = connection.ready(undefined, undefined, { token: 'a different document' });
  assert.equal(forged.onmessage, undefined);
  const current = connection.ready();
  assert.equal(typeof current.onmessage, 'function');
  connection.dispose();
});

test('reconnection never delivers old results to a replacement document or resets the frame rate budget', async () => {
  const pending = deferred();
  let calls = 0;
  const connection = bridge(() => {
    calls++;
    return calls === 1 ? pending.promise : {};
  });
  const oldPort = connection.ready();
  const oldHandler = oldPort.onmessage;
  const running = oldHandler({ data: { id: 1, action: 'echo', input: {} } });
  connection.load();
  const current = connection.ready();
  await oldHandler({ data: { id: 2, action: 'echo', input: {} } });
  pending.resolve({ value: 'old result' });
  await running;
  assert.equal(oldPort.responses.length, 0);
  assert.equal(current.responses.length, 0);
  for (let id = 1; id <= 35; id++) {
    await current.onmessage({ data: { id, action: 'echo', input: {} } });
  }
  assert.equal(calls, 30);
  connection.dispose();
});

test('frame requests serialize and disposed frames never receive late results', async () => {
  const pending = deferred();
  const connection = bridge(() => pending.promise);
  connection.ready();
  const queuedLoad = connection.loadListener;
  const challenge = connection.sent[0].challenge;
  const running = connection.port.onmessage({ data: { id: 1, action: 'echo', input: {} } });
  await connection.port.onmessage({ data: { id: 2, action: 'echo', input: {} } });
  assert.equal(connection.port.responses[0].error, 'Plugin execution is busy.');
  connection.dispose();
  queuedLoad();
  assert.equal(connection.sent[0].challenge, challenge);
  pending.resolve({ secret: 'must-not-be-delivered' });
  await running;
  assert.equal(connection.port.responses.length, 1);
});

test('cached documents request a fresh load without reusing their old capability', () => {
  const connection = bridge();
  const old = connection.ready();
  connection.restore({});
  connection.restore(undefined, 'https://untrusted.example');
  connection.restore(undefined, undefined, '/api/plugins/another/views/main/custom');
  assert.equal(connection.navigated, undefined);
  connection.restore();
  assert.match(
    connection.navigated,
    /^\/api\/plugins\/fixture\/views\/main\/custom#[0-9a-f-]{36}$/,
  );
  assert.equal(old.onmessage, null);
  const stale = connection.ready();
  assert.equal(stale.onmessage, undefined);
  connection.load();
  const current = connection.ready();
  assert.equal(typeof current.onmessage, 'function');
  connection.restore();
  assert.equal(typeof current.onmessage, 'function');
  connection.dispose();
});

test('custom dirty messages stay inside the frame capability boundary and requests are rate limited', async () => {
  const dirty = [];
  let calls = 0;
  const connection = bridge(
    async () => {
      calls++;
      return {};
    },
    (value) => dirty.push(value),
  );
  connection.ready();
  await connection.port.onmessage({ data: { type: 'dirty', dirty: true } });
  assert.deepEqual(dirty, [true]);
  for (let id = 1; id <= 40; id++) {
    await connection.port.onmessage({ data: { id, action: 'echo', input: {} } });
  }
  assert.equal(calls, 29);
  connection.dispose();
});

test('plugin routes support protected direct entry', () => {
  assert.equal(routeForPath('/plugins/'), 'plugins');
  assert.equal(safeReturnPath('/plugins'), '/plugins');
  assert.equal(safeReturnPath('/plugins/../../outside'), '/jobs');
});

test('plugin catalog ignores late account results and aborts pending reads', async () => {
  const pending = deferred();
  let signal;
  const fixture = await mountComponent('features/plugins/PluginsPage.vue', {
    request: (_path, options) => {
      signal = options.signal;
      return pending.promise;
    },
  });
  fixture.unmount();
  assert.equal(signal.aborted, true);
  pending.resolve({ plugins: [plugin] });
  await settle();
  assert.deepEqual(fixture.state.plugins, []);
});

test('predefined controls invoke only their declared action and ignore late responses', async () => {
  const pending = deferred();
  const requests = [];
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin, view: plugin.manifest.views[0] },
    globals: { registerUnsavedChanges: () => () => {} },
    browser: { addEventListener() {}, removeEventListener() {} },
    request: (path, options) => {
      requests.push({ path, ...options });
      return pending.promise;
    },
  });
  fixture.state.inputs['form:name'] = '<script>text</script>';
  const running = fixture.state.submit({
    id: 'form',
    type: 'form',
    action: 'echo',
    fields: [{ id: 'name', type: 'text' }],
  });
  assert.equal(requests[0].path, '/plugins/fixture/actions/echo');
  assert.equal(requests[0].body.input.name, '<script>text</script>');
  fixture.unmount();
  pending.resolve({ data: { result: 'late' } });
  await running;
  assert.equal(fixture.state.output.result, undefined);
  assert.equal(requests[0].signal.aborted, true);
});

test('unrelated plugin actions preserve unsaved form guards', async (t) => {
  const browser = { addEventListener() {}, removeEventListener() {}, confirm: () => false };
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin, view: plugin.manifest.views[0] },
    browser,
    request: async () => ({ data: {} }),
  });
  t.onTestFinished(fixture.unmount);
  fixture.state.inputs['first:name'] = 'First draft';
  fixture.state.inputs['second:name'] = 'Second draft';
  await fixture.state.submit({ id: 'refresh', type: 'button', action: 'echo' });
  assert.equal(confirmDiscardChanges(browser), false);
  await fixture.state.submit({
    id: 'first',
    type: 'form',
    action: 'echo',
    fields: [{ id: 'name', type: 'text' }],
  });
  assert.equal(confirmDiscardChanges(browser), false);
  await fixture.state.submit({
    id: 'second',
    type: 'form',
    action: 'echo',
    fields: [{ id: 'name', type: 'text' }],
  });
  assert.equal(confirmDiscardChanges(browser), true);
});

test('plugin errors are returned only to the current document and the request budget renews after one minute', async (t) => {
  let now = 1000;
  vi.spyOn(Date, 'now').mockImplementation(() => now);
  let calls = 0;
  const connection = bridge(async () => {
    calls++;
    throw new Error('Action denied.');
  });
  t.onTestFinished(connection.dispose);
  connection.ready();
  for (let id = 1; id <= 31; id++) {
    await connection.port.onmessage({ data: { id, action: 'echo', input: {} } });
  }
  assert.equal(calls, 30);
  assert.equal(connection.port.responses.length, 30);
  assert.deepEqual(connection.port.responses[0], { id: 1, error: 'Action denied.' });
  now += 60000;
  await connection.port.onmessage({ data: { id: 32, action: 'echo', input: {} } });
  assert.equal(calls, 31);
  assert.deepEqual(connection.port.responses.at(-1), { id: 32, error: 'Action denied.' });
});
