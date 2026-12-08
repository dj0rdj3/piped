import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountModel, deferred, settle } from '../../../support/component.js';
import { useExecutionSession } from '../../../../src/features/executions/useExecutionSession.ts';

async function streamingSession(t, { initialRun, request, truncated = true, props = {} } = {}) {
  const run = initialRun || {
    id: 'run-one',
    finished_at: 0,
    hosts: [
      { host_id: 'first', status: 'running' },
      { host_id: 'second', status: 'running' },
    ],
  };
  const sockets = [];
  class Socket {
    static OPEN = 1;
    constructor(url) {
      this.url = url;
      this.readyState = 0;
      this.sent = [];
      sockets.push(this);
    }
    open() {
      this.readyState = Socket.OPEN;
      this.onopen();
    }
    send(data) {
      this.sent.push(JSON.parse(data));
    }
    message(value) {
      return this.onmessage({ data: JSON.stringify(value) });
    }
    close(code = 1000) {
      if (this.readyState === 3) {
        return;
      }
      this.readyState = 3;
      this.onclose({ code });
    }
  }
  const previousSocket = globalThis.WebSocket;
  globalThis.WebSocket = Socket;
  t.onTestFinished(() => {
    globalThis.WebSocket = previousSocket;
  });
  const timers = new Map();
  const frames = new Map();
  let nextID = 0;
  const calls = [];
  const element = { scrollHeight: 600, clientHeight: 200, scrollTop: 400 };
  const fixture = mountModel(useExecutionSession, {
    props: { job: { id: 'job' }, initialRun: run, ...props },
    browser: {
      location: { origin: 'https://piped.invalid' },
      queueMicrotask: globalThis.queueMicrotask,
      setTimeout(callback, delay) {
        timers.set(++nextID, { callback, delay });
        return nextID;
      },
      clearTimeout(id) {
        timers.delete(id);
      },
      requestAnimationFrame(callback) {
        frames.set(++nextID, callback);
        return nextID;
      },
      cancelAnimationFrame(id) {
        frames.delete(id);
      },
    },
    prepare(state) {
      state.dialog.value = { showModal() {} };
      state.terminalComponent.value = { element };
    },
    request(path, options) {
      calls.push({ path, ...options });
      const override = request?.(path, options);
      if (override !== undefined) {
        return override;
      }
      if (path.endsWith('/runs')) {
        return Promise.resolve({ runs: [run] });
      }
      if (path.includes('/output')) {
        return Promise.resolve({ chunks: [{ id: 10, data: 'dGFpbAo=' }], truncated });
      }
      return Promise.resolve({ run, host_keys: [] });
    },
  });
  t.onTestFinished(fixture.unmount);
  await settle();
  return { ...fixture, run, sockets, timers, frames, calls, element };
}

test('live output is batched for rendering while status and input remain responsive', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  assert.equal(new URL(control.url).protocol, 'wss:');
  assert.equal(new URL(control.url).searchParams.get('after'), '10');
  control.open();
  assert.equal(h.state.streamConnected, false);
  output.open();
  assert.equal(h.state.streamConnected, true);
  h.state.input = 'draft';
  const sending = h.state.send('hello\n');
  await h.state.send('must not duplicate');
  assert.equal(control.sent.length, 1);
  await output.message({ type: 'output', chunks: [{ id: 11, data: 'bGl2ZQo=' }] });
  await output.message({ type: 'output', chunks: [{ id: 12, data: 'bW9yZQo=' }] });
  assert.equal(h.frames.size, 1);
  assert.equal(h.state.output, 'tail\n');
  const updated = { ...h.run, hosts: [{ host_id: 'first', status: 'failed' }] };
  await control.message({ type: 'state', run: updated, host_keys: [] });
  assert.equal(h.state.host.status, 'failed');
  await control.message({ type: 'input_result', id: control.sent[0].id });
  await sending;
  assert.equal(h.state.input, '');
  assert.equal(h.state.inputBusy, false);
  [...h.frames.values()][0]();
  await settle();
  assert.equal(h.state.output, 'tail\nlive\nmore\n');
  assert.equal(h.frames.size, 0);
});

test('history requested before connection opens is queued once and preserves its scroll anchor', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  await h.state.loadOlderOutput();
  assert.equal(output.sent.length, 0);
  control.open();
  output.open();
  await settle();
  assert.equal(h.state.historyLoading, true);
  assert.deepEqual(output.sent, [{ type: 'history', id: 1, before: 10, offset: 0 }]);
  await h.state.loadOlderOutput();
  assert.equal(output.sent.length, 1);
  h.element.scrollTop = 15;
  Object.defineProperty(h.element, 'scrollHeight', {
    configurable: true,
    get: () => 600 + (h.state.output.startsWith('older') ? 120 : 0),
  });
  await output.message({
    type: 'history',
    id: 1,
    chunks: [{ id: 9, data: 'b2xkZXIK' }],
    has_more: false,
  });
  await settle();
  assert.equal(h.state.output, 'older\ntail\n');
  assert.equal(h.element.scrollTop, 135);
  assert.equal(h.state.hasEarlierOutput, false);
  assert.equal(h.state.historyLoading, false);
  await h.state.jumpToLatest();
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.state.hasEarlierOutput, true);
  assert.equal(h.state.followingOutput, true);
});

test('history errors permit an explicit retry and late pages cannot replace a new host', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  control.open();
  output.open();
  const failed = h.state.loadOlderOutput();
  await output.message({ type: 'history', id: 1, error: 'History temporarily unavailable.' });
  await failed;
  assert.equal(h.state.error, 'History temporarily unavailable.');
  assert.equal(h.state.historyLoading, false);
  const stale = h.state.loadOlderOutput();
  h.state.hostID = 'second';
  h.state.selectHost();
  await output.message({ type: 'history', id: 2, chunks: [{ id: 9, data: 'c3RhbGU=' }] });
  await stale;
  await settle();
  assert.equal(h.state.error, '');
  assert.equal(h.state.historyLoading, false);
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.sockets.length, 4);
});

test('disconnect flushes pending output and reconnects from its durable cursor without resending input', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  control.open();
  output.open();
  h.state.input = 'keep this draft';
  const sending = h.state.send('once\n');
  await output.message({ type: 'output', chunks: [{ id: 11, data: 'bGFzdAo=' }] });
  output.close(1006);
  await sending;
  assert.match(h.state.error, /not confirmed/);
  assert.equal(h.state.input, 'keep this draft');
  assert.equal(h.state.streamConnected, false);
  assert.equal(h.state.output, 'tail\nlast\n');
  assert.equal(h.frames.size, 0);
  const reconnect = [...h.timers.values()][0];
  assert.equal(reconnect.delay, 1000);
  reconnect.callback();
  await settle();
  assert.equal(h.sockets.length, 4);
  assert.equal(new URL(h.sockets[2].url).searchParams.get('after'), '11');
  assert.equal(control.sent.length, 1);
  assert.equal(h.sockets[2].sent.length, 0);
});

test('authorization closure signs out and selection changes discard old socket events', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  control.open();
  output.open();
  output.close(4001);
  assert.equal(h.events.filter(([name]) => name === 'signed-out').length, 1);
  h.state.hostID = 'second';
  h.state.selectHost();
  await control.message({ type: 'state', run: { ...h.run, id: 'stale' }, host_keys: [] });
  await settle();
  assert.equal(h.state.run.id, 'run-one');
  assert.equal(h.state.hostID, 'second');
});

test('completion flushes final output and closes sockets when no older history remains', async (t) => {
  const h = await streamingSession(t, { truncated: false });
  const [control, output] = h.sockets;
  control.open();
  output.open();
  await output.message({ type: 'output', chunks: [{ id: 11, data: 'ZmluYWwK' }] });
  await output.message({ type: 'complete' });
  assert.equal(h.state.streamConnected, true);
  h.run.finished_at = 1;
  await control.message({ type: 'state', run: h.run, host_keys: [] });
  await settle();
  assert.equal(h.state.output, 'tail\nfinal\n');
  assert.equal(h.state.streamConnected, false);
  assert.equal(control.readyState, 3);
  assert.equal(output.readyState, 3);
  assert.equal(h.sockets.length, 2);
});

test('host-key approval follows the exact fingerprint and rejects duplicate or stale actions', async (t) => {
  const mutation = deferred();
  const h = await streamingSession(t, {
    request: (_path, options) => (options.method === 'POST' ? mutation.promise : undefined),
  });
  const key = { host_id: 'second', fingerprint: 'SHA256:reviewed' };
  h.state.applyRunState({ run: h.run, host_keys: [key] });
  assert.deepEqual(h.state.approval, key);
  assert.deepEqual(h.state.pending, undefined);
  const saving = h.state.decide(true);
  assert.equal(await h.state.action('cancel'), false);
  const write = h.calls.find((call) => call.method === 'POST');
  assert.equal(write.path, '/runs/run-one/hosts/second/host-key');
  assert.deepEqual(write.body, { fingerprint: key.fingerprint, accept: true });
  const replacement = { ...key, fingerprint: 'SHA256:changed' };
  h.state.applyRunState({ run: h.run, host_keys: [replacement] });
  mutation.resolve({});
  await saving;
  assert.deepEqual(h.state.approval, replacement);
  h.state.applyRunState({ run: h.run, host_keys: [] });
  await h.state.decide(false);
  assert.equal(h.state.approval, null);
  assert.equal(h.calls.filter((call) => call.method === 'POST').length, 1);
});

test('current control authentication failures clear busy state and report sign-out', async (t) => {
  const h = await streamingSession(t, {
    request: (_path, options) =>
      options.method === 'POST'
        ? Promise.reject(Object.assign(new Error('Session expired.'), { status: 401 }))
        : undefined,
  });
  assert.equal(await h.state.action('cancel'), false);
  assert.equal(h.state.error, 'Session expired.');
  assert.equal(h.state.busy, false);
  assert.equal(h.events.filter(([name]) => name === 'signed-out').length, 1);
});

test('scroll and keyboard history navigation pause following and latest restores it', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  control.open();
  output.open();
  h.state.onTerminalKey({ key: 'ArrowDown' });
  assert.equal(h.state.followingOutput, true);
  h.state.onTerminalKey({ key: 'PageUp' });
  assert.equal(h.state.followingOutput, false);
  h.element.scrollTop = 20;
  h.state.onTerminalScroll();
  await settle();
  assert.equal(h.state.historyLoading, true);
  await output.message({ type: 'history', id: 1, chunks: [], has_more: false });
  await settle();
  await h.state.jumpToLatest();
  assert.equal(h.state.followingOutput, true);
  h.state.terminalComponent = null;
  h.state.onTerminalScroll();
});

test('HTTP input fallback preserves an edited draft and ignores late failures after selection changes', async (t) => {
  const inputs = [];
  const h = await streamingSession(t, {
    request: (path, options) => {
      if (options.method === 'POST' && path.endsWith('/input')) {
        const pending = deferred();
        inputs.push(pending);
        return pending.promise;
      }
    },
  });
  h.state.input = 'first draft';
  const sending = h.state.send('first\n');
  h.state.input = 'new draft';
  inputs[0].resolve({});
  await sending;
  assert.equal(h.state.input, 'new draft');
  const stale = h.state.send('old host\n');
  h.state.hostID = 'second';
  h.state.selectHost();
  inputs[1].reject(Object.assign(new Error('Old session expired'), { status: 401 }));
  await stale;
  assert.equal(h.state.error, '');
  assert.equal(
    h.events.some(([name]) => name === 'signed-out'),
    false,
  );
  assert.equal(h.state.inputBusy, false);
});

test('current HTTP input failures report authorization once and cannot submit to a finished host', async (t) => {
  const h = await streamingSession(t, {
    request: (_path, options) =>
      options.method === 'POST'
        ? Promise.reject(Object.assign(new Error('Input session expired.'), { status: 401 }))
        : undefined,
  });
  await h.state.send('once');
  assert.equal(h.state.error, 'Input session expired.');
  assert.equal(h.events.filter(([name]) => name === 'signed-out').length, 1);
  h.state.applyRunState({
    run: { ...h.run, hosts: [{ host_id: 'first', status: 'succeeded' }] },
    host_keys: [],
  });
  await h.state.send('must not send');
  assert.equal(h.calls.filter((call) => call.method === 'POST').length, 1);
});

test('run selection restores remembered hosts and output independently', async (t) => {
  const second = {
    id: 'run-two',
    finished_at: 1,
    hosts: [{ host_id: 'other', status: 'succeeded' }],
  };
  const h = await streamingSession(t, {
    request: (path) =>
      path === '/runs/run-two' ? Promise.resolve({ run: second, host_keys: [] }) : undefined,
  });
  h.state.hostID = 'second';
  h.state.selectHost();
  await settle();
  h.state.runID = 'run-two';
  h.state.selectRun();
  await settle();
  assert.equal(h.state.hostID, 'other');
  assert.equal(h.state.output, 'tail\n');
  h.state.runID = 'run-one';
  h.state.selectRun();
  await settle();
  assert.equal(h.state.hostID, 'second');
  assert.equal(h.state.run.id, 'run-one');
});

test('empty histories and runs without hosts settle without opening streams', async (t) => {
  const empty = { id: 'empty', finished_at: 1, hosts: [] };
  const h = await streamingSession(t, { initialRun: empty });
  assert.equal(h.state.hostID, '');
  assert.equal(h.state.output, '');
  assert.equal(h.state.loading, false);
  assert.equal(h.sockets.length, 0);
  h.state.runID = '';
  h.state.selectRun();
  await h.state.jumpToLatest();
  await h.state.loadOlderOutput();
  assert.equal(h.state.run, null);
});

test('poll errors report current authorization failures and fall back after a deleted run', async (t) => {
  let missing = false;
  let failed = false;
  const fallback = { id: 'run-two', finished_at: 1, hosts: [] };
  const h = await streamingSession(t, {
    request: (path) => {
      if (path.endsWith('/runs')) {
        return Promise.resolve({ runs: [fallback] });
      }
      if (path === '/runs/run-one' && failed) {
        return Promise.reject(
          Object.assign(new Error(missing ? 'Run deleted.' : 'Session expired.'), {
            status: missing ? 404 : 401,
          }),
        );
      }
      if (path === '/runs/run-two') {
        return Promise.resolve({ run: fallback, host_keys: [] });
      }
    },
  });
  failed = true;
  h.state.selectHost();
  await settle();
  assert.equal(h.state.error, 'Session expired.');
  assert.equal(h.events.filter(([name]) => name === 'signed-out').length, 1);
  missing = true;
  h.state.selectHost();
  await settle();
  assert.equal(h.state.runID, 'run-two');
  assert.equal(h.state.run.id, 'run-two');
  assert.equal(h.state.error, '');
});

test('opening execution history chooses the latest run when no saved selection exists', async (t) => {
  const h = await streamingSession(t, { props: { initialRun: null, initialRunId: '' } });
  await settle();
  assert.equal(h.state.runID, 'run-one');
  assert.equal(h.state.hostID, 'first');
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.state.loading, false);
  assert.equal(h.sockets.length, 2);
});

test('an empty run listing remains empty without requesting a detail or terminal', async (t) => {
  const h = await streamingSession(t, {
    props: { initialRun: null, initialRunId: '' },
    request: (path) => (path.endsWith('/runs') ? Promise.resolve({ runs: [] }) : undefined),
  });
  assert.equal(h.state.runID, '');
  assert.equal(h.state.run, null);
  assert.equal(h.state.loading, false);
  assert.equal(h.sockets.length, 0);
  assert.deepEqual(
    h.calls.map((call) => call.path),
    ['/jobs/job/runs'],
  );
});

test('a confirmed host-key rejection clears only the reviewed approval', async (t) => {
  const h = await streamingSession(t);
  const key = { host_id: 'first', fingerprint: 'SHA256:reviewed' };
  h.state.applyRunState({ run: h.run, host_keys: [key] });
  await h.state.decide(false);
  const write = h.calls.find((call) => call.method === 'POST');
  assert.deepEqual(write.body, { fingerprint: key.fingerprint, accept: false });
  assert.equal(h.state.approval, null);
  assert.equal(h.state.busy, false);
});

test('a history response already received before a selection change cannot update the replacement view', async (t) => {
  const h = await streamingSession(t);
  const [control, output] = h.sockets;
  control.open();
  output.open();
  const loading = h.state.loadOlderOutput();
  const received = output.message({
    type: 'history',
    id: 1,
    chunks: [{ id: 9, data: 'c3RhbGU=' }],
    has_more: false,
  });
  h.state.hostID = 'second';
  h.state.selectHost();
  await received;
  await loading;
  await settle();
  assert.equal(h.state.hostID, 'second');
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.state.error, '');
  assert.equal(h.state.historyLoading, false);
});

for (const props of [{}, { initialRun: null, initialRunId: '' }]) {
  test(`late run details are ignored during ${props.initialRun === null ? 'history lookup' : 'known selection'}`, async (t) => {
    const detail = deferred();
    let first = true;
    const h = await streamingSession(t, {
      props,
      request(path) {
        if (path === '/runs/run-one' && first) {
          first = false;
          return detail.promise;
        }
      },
    });
    assert.equal(h.state.loading, true);
    h.state.hostID = 'second';
    h.state.selectHost();
    await settle();
    detail.resolve({ run: { id: 'stale', hosts: [{ host_id: 'first' }] }, host_keys: [] });
    await settle();
    assert.equal(h.state.run.id, 'run-one');
    assert.equal(h.state.hostID, 'second');
    assert.equal(h.state.output, 'tail\n');
    assert.equal(h.state.error, '');
  });
}

test('periodic history refreshes keep a live stream and avoid duplicate terminal reads', async (t) => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  const h = await streamingSession(t);
  await settle();
  assert.equal(h.sockets.length, 2);
  const before = h.calls.length;
  await h.state.readOutput(new AbortController().signal);
  assert.equal(h.calls.length, before);
  vi.advanceTimersByTime(10000);
  await settle();
  assert.equal(h.calls.length, before + 1);
  assert.equal(h.calls.at(-1).path, '/jobs/job/runs');
  assert.equal(h.sockets.length, 2);
});

test('a queued paint from a previous terminal cannot overwrite the selected host', async (t) => {
  const h = await streamingSession(t);
  h.sockets[0].open();
  h.sockets[1].open();
  await h.sockets[1].message({ type: 'output', chunks: [{ id: 11, data: 'c3RhbGUK' }] });
  const queuedPaint = [...h.frames.values()][0];
  assert.equal(typeof queuedPaint, 'function');
  h.state.hostID = 'second';
  h.state.selectHost();
  await settle();
  assert.equal(h.frames.size, 0);
  queuedPaint();
  await settle();
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.state.hostID, 'second');
  assert.equal(h.state.error, '');
});

test('a cancelled HTTP tail cannot reopen a stream or replace output after a host switch', async (t) => {
  const pending = deferred();
  let signal;
  const h = await streamingSession(t, {
    request(path, options) {
      if (path.includes('/hosts/first/output')) {
        signal = options.signal;
        return pending.promise;
      }
    },
  });
  assert.equal(h.sockets.length, 0);
  h.state.hostID = 'second';
  h.state.selectHost();
  await settle();
  assert.equal(signal.aborted, true);
  assert.equal(h.state.output, 'tail\n');
  pending.resolve({ chunks: [{ id: 99, data: 'c3RhbGUK' }], truncated: false });
  await settle();
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.sockets.length, 2);
  assert.match(h.sockets[0].url, /\/hosts\/second\/terminal/);
});
