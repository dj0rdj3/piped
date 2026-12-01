import assert from 'node:assert/strict';
import { test } from 'vitest';
import { mountModel, deferred, settle } from '../../../support/component.js';
import { useJobDraft } from '../../../../src/features/jobs/useJobDraft.js';

async function draft(t, { mode = 'edit', request } = {}) {
  const timers = new Map();
  let nextID = 0;
  const calls = [];
  const fixture = mountModel(useJobDraft, {
    props: {
      mode,
      target: { id: 'job', name: 'Job', version: 2, host_ids: ['host'], secret_names: ['TOKEN'] },
    },
    browser: {
      setTimeout(callback, delay) {
        assert.equal(delay, 300);
        timers.set(++nextID, callback);
        return nextID;
      },
      clearTimeout(id) {
        timers.delete(id);
      },
    },
    request(path, options) {
      calls.push({ path, ...options });
      const result = request?.(path, options);
      if (result !== undefined) {
        return result;
      }
      if (path === '/hosts') {
        return Promise.resolve({ hosts: [{ id: 'host', tags: [] }] });
      }
      if (path === '/notifications') {
        return Promise.resolve({ targets: [] });
      }
      throw new Error(`Unexpected request: ${path}`);
    },
  });
  t.onTestFinished(fixture.unmount);
  await settle();
  return { ...fixture, timers, calls };
}

test('schedule preview cancels stale requests and never applies their errors or occurrences', async (t) => {
  const responses = [];
  const h = await draft(t, {
    request(path, options) {
      if (path.startsWith('/jobs/schedule-preview')) {
        const pending = deferred();
        responses.push({ ...pending, signal: options.signal });
        return pending.promise;
      }
    },
  });
  assert.equal(h.state.title, 'Edit job');
  h.state.cronSchedule = '0 1 * * *';
  await settle();
  assert.equal(h.state.previewLoading, true);
  const first = [...h.timers.values()].at(-1)();
  h.state.cronSchedule = '0 2 * * *';
  await settle();
  assert.equal(responses[0].signal.aborted, true);
  const latest = [...h.timers.values()].at(-1)();
  responses[1].resolve({ occurrences: ['2026-12-02T02:00:00Z'] });
  await latest;
  responses[0].reject(Object.assign(new Error('Stale session expired'), { status: 401 }));
  await first;
  assert.deepEqual(h.state.preview, ['2026-12-02T02:00:00Z']);
  assert.equal(h.state.previewError, '');
  assert.equal(h.state.previewLoading, false);
  assert.equal(
    h.events.some(([name]) => name === 'auth-error'),
    false,
  );
  h.state.cronSchedule = 'invalid';
  await settle();
  const failed = [...h.timers.values()].at(-1)();
  responses[2].reject(Object.assign(new Error('Preview session expired'), { status: 401 }));
  await failed;
  assert.equal(h.state.previewError, 'Preview session expired');
  assert.equal(h.state.previewLoading, false);
  assert.deepEqual(h.state.preview, []);
  assert.equal(h.events.filter(([name]) => name === 'auth-error').length, 1);
  h.state.cronSchedule = '   ';
  await settle();
  assert.equal(h.state.previewError, '');
  assert.equal(h.timers.size, 0);
});

test('closing a job draft aborts preview work and clears secret inputs', async (t) => {
  const response = deferred();
  let signal;
  const h = await draft(t, {
    request(path, options) {
      if (path.startsWith('/jobs/schedule-preview')) {
        signal = options.signal;
        return response.promise;
      }
    },
  });
  h.state.cronSchedule = '* * * * *';
  h.state.secretInputs[0].value = 'private draft';
  await settle();
  const pending = [...h.timers.values()][0]();
  h.unmount();
  assert.equal(signal.aborted, true);
  assert.equal(h.state.secretInputs[0].value, '');
  response.resolve({ occurrences: ['must not appear'] });
  await pending;
  assert.deepEqual(h.state.preview, []);
});

test('failed job writes clear secrets, preserve validation feedback, and cannot duplicate submissions', async (t) => {
  const response = deferred();
  const h = await draft(t, {
    request: (path, options) =>
      path === '/jobs/job' && options.method === 'PUT' ? response.promise : undefined,
  });
  h.state.secretInputs[0].value = 'write-only';
  const saving = h.state.submit();
  await h.state.submit();
  assert.equal(h.calls.filter((call) => call.method === 'PUT').length, 1);
  response.reject(Object.assign(new Error('Save session expired'), { status: 401 }));
  await saving;
  assert.equal(h.state.secretInputs[0].value, '');
  assert.equal(h.state.error, 'Save session expired');
  assert.equal(h.state.busy, false);
  assert.deepEqual(h.events, [['auth-error']]);
  h.state.script = 'x'.repeat(65537);
  await h.state.submit();
  assert.equal(h.calls.filter((call) => call.method === 'PUT').length, 1);
});

test('late job failures after unmount never change feedback or emit authorization events', async (t) => {
  const response = deferred();
  const h = await draft(t, {
    request: (path) => (path === '/jobs/job' ? response.promise : undefined),
  });
  const saving = h.state.submit();
  h.unmount();
  response.reject(Object.assign(new Error('Stale session'), { status: 401 }));
  await saving;
  assert.equal(h.state.error, '');
  assert.deepEqual(h.events, []);
});

test('host ordering accepts only valid adjacent moves and keeps hidden selections', async (t) => {
  const h = await draft(t);
  h.state.toggleHost('host');
  assert.deepEqual(h.state.hostIDs, []);
  h.state.toggleHost('host');
  assert.deepEqual(h.state.hostIDs, ['host']);
  h.state.hostIDs = ['first', 'second', 'hidden'];
  h.state.moveHost('missing', 1);
  h.state.moveHost('first', -1);
  h.state.moveHost('hidden', 1);
  assert.deepEqual(h.state.hostIDs, ['first', 'second', 'hidden']);
  h.state.moveHost('second', -1);
  assert.deepEqual(h.state.hostIDs, ['second', 'first', 'hidden']);
  h.state.moveHost('first', 1);
  assert.deepEqual(h.state.hostIDs, ['second', 'hidden', 'first']);
});
