import assert from 'node:assert/strict';
import { Blob } from 'node:buffer';
import { beforeEach, afterEach, test, vi } from 'vitest';
import { start } from '../../../../src/features/plugins/remote-view-runtime.ts';
import { createPluginRenderer } from '../../../../src/features/plugins/remote-view-renderer.ts';

vi.mock('../../../../src/features/plugins/remote-view-renderer.ts', () => ({
  createPluginRenderer: vi.fn(),
}));

let workers;
let blobs;
let sdk;
let renderer;
beforeEach(() => {
  workers = [];
  blobs = [];
  sdk = { ready: Promise.resolve({ color: 'dark' }), setDirty: vi.fn(), invoke: vi.fn() };
  window.PipedPlugin = sdk;
  renderer = { mutate: vi.fn(), close: vi.fn() };
  createPluginRenderer.mockReturnValue(renderer);
  vi.stubGlobal('Blob', Blob);
  vi.stubGlobal('__PIPED_PLUGIN_WORKER__', '/* trusted worker bootstrap */');
  vi.stubGlobal(
    'Worker',
    class {
      constructor(url) {
        this.url = url;
        this.listeners = {};
        this.postMessage = vi.fn();
        this.terminate = vi.fn();
        workers.push(this);
      }
      addEventListener(type, listener) {
        this.listeners[type] = listener;
      }
    },
  );
  vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
    blobs.push(blob);
    return 'blob:isolated-worker';
  });
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
});
afterEach(() => {
  window.dispatchEvent(new Event('pagehide'));
  delete window.PipedPlugin;
});

async function fixture(source = '<p id="result">Waiting</p>') {
  await start(source);
  const worker = workers[0];
  return {
    worker,
    message: (data) => worker.listeners.message({ data }),
    source: await blobs[0].text(),
  };
}

test('only trusted renderer code enters the iframe DOM; package code and inline handlers enter the worker', async () => {
  const { worker, source } = await fixture(
    '<button onclick="globalThis.called=true" oninput="globalThis.edited=true">Run</button><script>var shared=1;</script><script type="text/javascript">shared++;</script><script type="application/javascript"></script><script type="application/json">{"inert":true}</script>',
  );
  assert.deepEqual(worker.postMessage.mock.calls, [[{ type: 'init', theme: { color: 'dark' } }]]);
  assert.equal(document.querySelector('button,script'), null);
  assert.match(source, /trusted worker bootstrap/);
  assert.match(source, /startPluginWorker/);
  assert.match(source, /addEventListener\('click',function\(event\)/);
  assert.match(source, /addEventListener\('input',function\(event\)/);
  assert.match(source, /var shared=1;/);
  assert.match(source, /shared\+\+;/);
  assert.ok(!source.includes('onclick='));
  const send = createPluginRenderer.mock.calls[0][1];
  send({ type: 'event', node: '7' });
  assert.deepEqual(worker.postMessage.mock.calls.at(-1), [{ type: 'event', node: '7' }]);
});

test('module and external scripts fail before creating any worker or live markup', async () => {
  for (const source of [
    '<script src="https://canary.invalid"></script>',
    '<script type="module">import "x";</script>',
  ]) {
    await assert.rejects(start(source), /inline classic scripts/);
  }
  assert.equal(workers.length, 0);
  assert.equal(document.body.childElementCount, 0);
});

test('validated rendering, dirty state and SDK calls cross the private host boundary', async () => {
  const { worker, message } = await fixture();
  await message({ type: 'render', records: [[2, 'result', 'Complete']] });
  assert.deepEqual(renderer.mutate.mock.calls, [[[[2, 'result', 'Complete']]]]);
  await message({ type: 'dirty', dirty: true });
  assert.deepEqual(sdk.setDirty.mock.calls, [[true]]);
  sdk.invoke.mockResolvedValueOnce({ result: 'complete' });
  await message({ type: 'invoke', id: 1, action: 'echo', input: { value: 'public' } });
  assert.deepEqual(sdk.invoke.mock.calls, [['echo', { value: 'public' }]]);
  assert.deepEqual(worker.postMessage.mock.calls.at(-1), [
    { type: 'result', id: 1, data: { result: 'complete' } },
  ]);
  sdk.invoke.mockRejectedValueOnce(new Error('Capability denied'));
  await message({ type: 'invoke', id: 2, action: 'unknown', input: {} });
  assert.deepEqual(worker.postMessage.mock.calls.at(-1), [
    { type: 'result', id: 2, error: 'Capability denied' },
  ]);
  for (const packet of [
    null,
    { type: 'dirty', dirty: 'yes' },
    { type: 'invoke', id: 0, action: 'echo', input: {} },
    { type: 'invoke', id: 1.5, action: 'echo', input: {} },
    { type: 'invoke', id: 3, action: null, input: {} },
    { type: 'invoke', id: 3, action: 'echo', input: [] },
    { type: 'invoke', id: 3, action: 'echo', input: { value: 'x'.repeat(65536) } },
  ]) {
    await message(packet);
  }
  assert.equal(sdk.invoke.mock.calls.length, 2);
  assert.equal(sdk.setDirty.mock.calls.length, 1);
  assert.equal(worker.terminate.mock.calls.length, 0);
});

test('malformed worker packets and rendering failures close the view without exposing raw errors', async () => {
  for (const failure of ['packet', 'render', 'dirty', 'worker']) {
    workers = [];
    const { worker, message } = await fixture();
    if (failure === 'packet') {
      await message(new ArrayBuffer(8));
    } else if (failure === 'render') {
      renderer.mutate.mockImplementationOnce(() => {
        throw new Error('PRIVATE_RAW_RENDER_FAILURE');
      });
      await message({ type: 'render', records: [] });
    } else if (failure === 'dirty') {
      sdk.setDirty.mockRejectedValueOnce(new Error('PRIVATE_RAW_HOST_FAILURE'));
      await message({ type: 'dirty', dirty: true });
    } else {
      const preventDefault = vi.fn();
      worker.listeners.error({ preventDefault });
      assert.equal(preventDefault.mock.calls.length, 1);
      worker.listeners.error({ preventDefault });
    }
    assert.equal(worker.terminate.mock.calls.length, 1);
    assert.match(document.body.textContent, /plugin_view_failed/);
    assert.ok(!document.body.textContent.includes('PRIVATE_RAW'));
    await message({ type: 'dirty', dirty: true });
    document.body.replaceChildren();
  }
});

test('message bursts are bounded and the rate budget renews after a second', async () => {
  let now = 1000;
  vi.spyOn(Date, 'now').mockImplementation(() => now);
  const { worker, message } = await fixture();
  for (let index = 0; index < 256; index++) {
    await message({ type: 'unrecognized' });
  }
  assert.equal(worker.terminate.mock.calls.length, 0);
  now = 2000;
  await message({ type: 'unrecognized' });
  for (let index = 0; index < 256; index++) {
    await message({ type: 'unrecognized' });
  }
  assert.equal(worker.terminate.mock.calls.length, 1);
});

test('leaving the document terminates the worker and suppresses late SDK responses', async () => {
  const { worker, message } = await fixture();
  let resolve;
  sdk.invoke.mockImplementationOnce(
    () =>
      new Promise((complete) => {
        resolve = complete;
      }),
  );
  const pending = message({ type: 'invoke', id: 1, action: 'echo', input: {} });
  window.dispatchEvent(new Event('pagehide'));
  resolve({ value: 'late' });
  await pending;
  assert.equal(worker.postMessage.mock.calls.length, 1);
  assert.equal(worker.terminate.mock.calls.length, 1);
  assert.ok(URL.revokeObjectURL.mock.calls.some(([url]) => url === 'blob:isolated-worker'));
});

test('a closed output channel fails the view rather than replaying a privileged action', async () => {
  const { worker, message } = await fixture();
  sdk.invoke.mockResolvedValueOnce({ value: 'complete' });
  worker.postMessage.mockImplementationOnce(() => {
    throw new Error('Channel closed');
  });
  await message({ type: 'invoke', id: 1, action: 'echo', input: {} });
  assert.equal(sdk.invoke.mock.calls.length, 1);
  assert.equal(worker.terminate.mock.calls.length, 1);
});
