import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';
import { click, enter, installTerminalLayout, submit } from '../../../support/dom.js';
import { job } from '../../../support/resources.js';

test('a bounded reading window offers newer output without losing terminal controls', async () => {
  installTerminalLayout();
  const sockets = [];
  vi.stubGlobal(
    'WebSocket',
    class {
      static OPEN = 1;
      readyState = 0;
      constructor() {
        sockets.push(this);
      }
      send() {}
      close() {
        this.readyState = 3;
      }
    },
  );
  const later = deferred();
  const run = {
    id: 'window-run',
    finished_at: 0,
    hosts: [{ host_id: 'host', name: 'Host', status: 'running' }],
  };
  const view = await mountView('features/executions/ExecutionDialog.vue', {
    props: { job, initialRun: run },
    request: async (path) => {
      if (path.includes('after=265')) {
        return later.promise;
      }
      if (path.endsWith('/runs')) {
        return { runs: [run] };
      }
      if (path.includes('/output')) {
        return { chunks: [{ id: 10, data: btoa('tail\n') }], truncated: true };
      }
      return { run, host_keys: [] };
    },
  });
  for (const socket of sockets) {
    socket.readyState = 1;
    socket.onopen();
  }
  const terminal = view.element.querySelector('[aria-label="Host terminal output"]');
  terminal.dispatchEvent(new Event('pointerdown', { bubbles: true }));
  let id = 10;
  for (let page = 0; page < 17; page++) {
    await sockets[1].onmessage({
      data: JSON.stringify({
        type: 'output',
        chunks: Array.from({ length: 16 }, () => ({ id: ++id, data: btoa('x'.repeat(4096)) })),
      }),
    });
  }
  await new Promise((resolve) => window.requestAnimationFrame(resolve));
  await settle();
  const newer = [...view.element.querySelectorAll('button')].find(
    (button) => button.textContent.trim() === 'Load newer output',
  );
  assert.ok(newer);
  await click(newer);
  assert.equal(newer.disabled, true);
  assert.equal(newer.textContent.trim(), 'Loading...');
  assert.ok(view.element.querySelector('#terminal-input'));
  later.resolve({
    chunks: Array.from({ length: 16 }, (_, index) => ({
      id: 266 + index,
      data: btoa('x'.repeat(4096)),
    })),
  });
  await settle();
  assert.equal(newer.disabled, false);
  assert.ok(view.element.querySelector('[aria-label="Jump to latest"]'));
});

test('execution dialog renders live controls, verified host-key decisions and selectable history', async () => {
  installTerminalLayout();
  const sockets = [];
  vi.stubGlobal(
    'WebSocket',
    class {
      static OPEN = 1;
      readyState = 0;
      constructor(url) {
        this.url = url;
        sockets.push(this);
      }
      close() {
        this.closed = true;
      }
    },
  );
  const run = {
    id: 'run-one',
    status: 'running',
    trigger: 'manual',
    started_at: '2026-12-01T08:00:00Z',
    execution_mode: 'parallel',
    stop_on_failure: true,
    hosts: [
      { host_id: 'first', name: 'First host', status: 'running' },
      {
        host_id: 'second',
        name: 'Second host',
        status: 'failed',
        finished_at: '2026-12-01T08:01:00Z',
        message: 'Connection refused',
      },
    ],
  };
  const key = {
    host_id: 'first',
    address: '127.0.0.1',
    port: 22,
    fingerprint: 'SHA256:reviewed',
    previous_fingerprint: 'SHA256:old',
    public_key: 'ssh-ed25519 PUBLIC fixture',
  };
  let failedDecision = false;
  const request = vi.fn(async (path, options) => {
    if (options.method === 'POST') {
      if (path.endsWith('/host-key') && !options.body.accept && !failedDecision) {
        failedDecision = true;
        throw new Error('Decision unavailable');
      }
      return {};
    }
    if (path.endsWith('/runs')) {
      return { runs: [run] };
    }
    if (path.includes('/output')) {
      return { chunks: [{ id: 1, data: btoa('fixture output\n') }], truncated: false };
    }
    return { run, host_keys: [key] };
  });
  const view = await mountView('features/executions/ExecutionDialog.vue', {
    props: { job, initialRun: run },
    request,
  });
  assert.match(view.element.textContent, /The host key has changed/);
  assert.match(view.element.textContent, /SHA256:reviewed/);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Accept',
    ),
  );
  const decision = request.mock.calls.find(([path]) => path.endsWith('/host-key'));
  assert.deepEqual(decision[1].body, { fingerprint: key.fingerprint, accept: true });
  assert.equal(view.element.querySelector('#host-key-title'), null);
  const button = (label) =>
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === label,
    );
  await click(button('Review host key'));
  await click(button('Deny'));
  assert.match(
    view.element.querySelector('#host-key-title').closest('dialog').textContent,
    /Decision unavailable/,
  );
  await click(button('Deny'));
  assert.equal(view.element.querySelector('#host-key-title'), null);
  await click(button('Review host key'));
  await click(view.element.querySelector('[aria-label="Close dialog"]'));
  assert.equal(view.element.querySelector('#host-key-title'), null);
  await enter(view.element.querySelector('select'), run.id, 'change');
  const dialog = view.element.querySelector('dialog');
  dialog.dispatchEvent(new Event('pointerdown', { bubbles: true }));
  dialog.dispatchEvent(new Event('pointercancel', { bubbles: true }));
  dialog.dispatchEvent(new Event('cancel', { cancelable: true }));
  assert.equal(view.events.at(-1)[0], 'close');
  await enter(view.element.querySelector('#terminal-input'), 'fixture command');
  await submit(view.element.querySelector('form'));
  assert.deepEqual(request.mock.calls.find(([path]) => path.endsWith('/input'))[1].body, {
    data: 'fixture command\n',
  });
  assert.equal(view.element.querySelector('#terminal-input').value, '');
  for (const key of ['c', 'd']) {
    view.element
      .querySelector('#terminal-input')
      .dispatchEvent(
        new KeyboardEvent('keydown', { key, ctrlKey: true, bubbles: true, cancelable: true }),
      );
    await settle();
  }
  assert.deepEqual(
    request.mock.calls
      .filter(([path]) => path.endsWith('/input'))
      .slice(-2)
      .map(([, options]) => options.body.data),
    ['\u0003', '\u0004'],
  );
  for (const label of ['Ctrl+C', 'Ctrl+D', 'Cancel host']) {
    await click(
      [...view.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === label,
      ),
    );
  }
  assert.ok(request.mock.calls.some(([path]) => path.endsWith('/cancel')));
  const terminal = view.element.querySelector('[aria-label="Host terminal output"]');
  terminal.dispatchEvent(new WheelEvent('wheel', { deltaY: -10, bubbles: true }));
  await settle();
  assert.ok(view.element.querySelector('[aria-label="Jump to latest"]'));
  await click(view.element.querySelector('[aria-label="Jump to latest"]'));
  assert.equal(view.element.querySelector('[aria-label="Jump to latest"]'), null);
  await click(
    [...view.element.querySelectorAll('[aria-label="Execution hosts"] button')].find((button) =>
      button.textContent.includes('Second host'),
    ),
  );
  assert.match(view.element.textContent, /Connection refused/);
  assert.equal(view.element.querySelector('#terminal-input'), null);
  await click(view.element.querySelector('[aria-label="Close executions"]'));
  assert.equal(view.events.at(-1)[0], 'close');
  view.unmount();
  assert.ok(sockets.every((socket) => socket.closed));
});

test('execution history renders loading, empty and failed responses without fabricating output', async () => {
  const pending = deferred();
  const view = await mountView('features/executions/ExecutionDialog.vue', {
    props: { job },
    request: () => pending.promise,
  });
  assert.match(view.element.textContent, /Loading executions/);
  pending.resolve({ runs: [] });
  await settle();
  assert.match(view.element.textContent, /No executions yet/);
  view.unmount();
  const failed = await mountView('features/executions/ExecutionDialog.vue', {
    props: { job },
    request: async () => {
      throw Object.assign(new Error('Session expired'), { status: 401 });
    },
  });
  assert.match(failed.element.textContent, /Session expired/);
  assert.deepEqual(failed.events, [['signed-out']]);
});

test('execution backdrop scrolling targets the terminal or the empty dialog body', async () => {
  installTerminalLayout();
  for (const populated of [false, true]) {
    const run = {
      id: 'scroll-run',
      finished_at: 100,
      hosts: [{ host_id: 'host', name: 'Host', status: 'succeeded' }],
    };
    const view = await mountView('features/executions/ExecutionDialog.vue', {
      props: { job },
      request: async (path) => {
        if (path.endsWith('/runs')) {
          return { runs: populated ? [run] : [] };
        }
        if (path.includes('/output')) {
          return { chunks: [], truncated: false };
        }
        return { run, host_keys: [] };
      },
    });
    const dialog = view.element.querySelector('dialog');
    const content =
      view.element.querySelector('[aria-label="Host terminal output"]') ||
      dialog.querySelector('.overflow-y-auto');
    const before = content.scrollTop;
    const wheel = new WheelEvent('wheel', { bubbles: true, cancelable: true, deltaY: 80 });
    dialog.dispatchEvent(wheel);
    assert.equal(wheel.defaultPrevented, true);
    assert.equal(content.scrollTop, before + 80);
    assert.equal(dialog.scrollTop, 0);
    view.unmount();
  }
});
