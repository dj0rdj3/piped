import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountModel, settle } from '../../../support/component.js';

// These boundary fixtures deliberately retain already-dispatched callbacks.
// The real poller/socket cancellation contracts are tested in their own suites;
// the session must also reject stale work when a transport cannot cancel it.
async function session(t, request) {
  let poll;
  const sockets = [];
  vi.doMock('../../../../src/features/executions/execution-poller.js', () => ({
    createExecutionPoller(options) {
      poll = options;
      return {
        refresh: (options = {}) => poll.load(options, new AbortController().signal),
        stop() {},
      };
    },
  }));
  vi.doMock('../../../../src/features/executions/terminal-socket.js', () => ({
    createTerminalSocket(callbacks) {
      const socket = { callbacks, connected: true, close: vi.fn(), loadHistory: vi.fn() };
      sockets.push(socket);
      return socket;
    },
  }));
  t.onTestFinished(() => {
    vi.doUnmock('../../../../src/features/executions/execution-poller.js');
    vi.doUnmock('../../../../src/features/executions/terminal-socket.js');
    vi.resetModules();
  });
  const { useExecutionSession } =
    await import('../../../../src/features/executions/useExecutionSession.js');
  const run = {
    id: 'run',
    finished_at: 0,
    hosts: [
      { host_id: 'first', status: 'running' },
      { host_id: 'second', status: 'running' },
    ],
  };
  const timers = vi.fn();
  const h = mountModel(useExecutionSession, {
    props: { job: { id: 'job' }, initialRun: run },
    browser: {
      location: { origin: 'https://piped.invalid' },
      setTimeout: timers,
      clearTimeout() {},
      cancelAnimationFrame() {},
    },
    prepare: (state) => {
      state.dialog.value = { showModal() {} };
    },
    request: async (path, options) => {
      const value = request?.(path, options);
      if (value !== undefined) {
        return value;
      }
      if (path === '/jobs/job/runs') {
        return { runs: [run] };
      }
      if (path === '/runs/run') {
        return { run, host_keys: [] };
      }
      assert.match(path, /^\/runs\/run\/hosts\/(first|second)\/output\?(tail=1|after=\d+)$/);
      return { chunks: [{ id: 1, data: 'dGFpbAo=' }], truncated: false };
    },
  });
  t.onTestFinished(h.unmount);
  await settle();
  return { ...h, poll, sockets, timers };
}

test('uncancellable old reads and callbacks cannot replace the current host or schedule reconnects', async (t) => {
  const pending = deferred();
  let hold = false;
  const h = await session(t, (path) =>
    hold && path.includes('/hosts/first/output') ? pending.promise : undefined,
  );
  assert.equal(h.state.output, 'tail\n');
  const old = h.sockets[0];
  old.callbacks.onClose();
  const initialTimers = h.timers.mock.calls.length;
  hold = true;
  const staleRead = h.state.readOutput(new AbortController().signal);
  h.state.hostID = 'second';
  h.state.selectHost();
  await settle();
  assert.equal(h.sockets.length, 2);
  pending.resolve({ chunks: [{ id: 99, data: 'c3RhbGUK' }], truncated: false });
  await staleRead;
  old.callbacks.onClose();
  assert.equal(h.state.hostID, 'second');
  assert.equal(h.state.output, 'tail\n');
  assert.equal(h.sockets.length, 2);
  assert.equal(h.timers.mock.calls.length, initialTimers);
  h.unmount();
  h.poll.onError(Object.assign(new Error('Old account expired'), { status: 401 }));
  assert.equal(h.state.error, '');
  assert.equal(
    h.events.some(([name]) => name === 'signed-out'),
    false,
  );
});

test('an inconsistent empty truncated tail cannot send a history request without a cursor', async (t) => {
  const h = await session(t, (path) =>
    path.includes('/output') ? { chunks: [], truncated: true } : undefined,
  );
  assert.equal(h.state.output, '');
  await h.state.loadOlderOutput();
  assert.equal(h.sockets.length, 1);
  assert.equal(h.sockets[0].loadHistory.mock.calls.length, 0);
  assert.equal(h.state.historyLoading, false);
  assert.equal(h.state.error, '');
});
