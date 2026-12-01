import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, settle } from '../../../support/component.js';
import { job, resourceRequest, user } from '../../../support/resources.js';

const saved = { jobID: 'a'.repeat(32), runID: 'b'.repeat(32), hostID: 'c'.repeat(32) };

for (const expired of [false, true]) {
  test(`restoring an execution outside the first page ${expired ? 'reports session expiry' : 'loads its exact job'}`, async (t) => {
    window.localStorage.setItem(`piped.execution-view.${user.id}`, JSON.stringify(saved));
    const reads = [];
    const fixture = await mountComponent('features/jobs/JobsPage.vue', {
      props: { currentUserId: user.id },
      browser: {
        localStorage: window.localStorage,
        setInterval: () => 1,
        clearInterval() {},
      },
      request: async (path, options) => {
        assert.equal(options.method, undefined);
        reads.push(path);
        if (path === `/jobs?ids=${saved.jobID}`) {
          if (expired) {
            throw Object.assign(new Error('Session expired'), { status: 401 });
          }
          return { jobs: [{ ...job, id: saved.jobID }] };
        }
        return resourceRequest(path, options);
      },
    });
    t.onTestFinished(fixture.unmount);
    await settle();
    assert.equal(reads.filter((path) => path === `/jobs?ids=${saved.jobID}`).length, 1);
    if (expired) {
      assert.equal(fixture.state.execution, null);
      assert.deepEqual(fixture.events, [['signed-out']]);
    } else {
      assert.equal(fixture.state.execution.job.id, saved.jobID);
      assert.equal(fixture.state.execution.runID, saved.runID);
      assert.equal(fixture.state.execution.hostID, saved.hostID);
    }
  });
}

test('summary polling waits for initial data, skips hidden pages and reports current authorization loss', async (t) => {
  const pending = deferred();
  let tick;
  let hidden = false;
  let expired = false;
  vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() =>
    hidden ? 'hidden' : 'visible',
  );
  const reads = [];
  const fixture = await mountComponent('features/jobs/JobsPage.vue', {
    props: { currentUserId: user.id },
    browser: {
      localStorage: window.localStorage,
      setInterval(callback, delay) {
        assert.equal(delay, 10000);
        tick = callback;
        return 1;
      },
      clearInterval() {},
    },
    request: async (path, options) => {
      reads.push(path);
      if (path.startsWith('/jobs?') && !path.includes('ids=')) {
        return pending.promise;
      }
      if (path === `/jobs?ids=${job.id}`) {
        if (expired) {
          throw Object.assign(new Error('Session expired'), { status: 401 });
        }
        return { jobs: [{ ...job, name: 'Updated job' }] };
      }
      return resourceRequest(path, options);
    },
  });
  t.onTestFinished(fixture.unmount);
  await tick();
  assert.equal(reads.length, 2);
  pending.resolve(await resourceRequest('/jobs?limit=22&q='));
  await settle();
  hidden = true;
  await tick();
  assert.equal(reads.length, 2);
  hidden = false;
  await tick();
  assert.equal(fixture.state.jobs[0].name, 'Updated job');
  expired = true;
  await tick();
  assert.deepEqual(fixture.events, [['signed-out']]);
  assert.equal(fixture.state.jobs[0].name, 'Updated job');
});

test('concurrent start gestures create one admission and preserve its optimistic version', async (t) => {
  const pending = deferred();
  const writes = [];
  const fixture = await mountComponent('features/jobs/JobsPage.vue', {
    props: { currentUserId: user.id },
    browser: { localStorage: window.localStorage, setInterval: () => 1, clearInterval() {} },
    request: (path, options) => {
      if (!options.method) {
        return resourceRequest(path, options);
      }
      assert.equal(path, `/jobs/${job.id}/run`);
      assert.equal(options.method, 'POST');
      writes.push(options.body);
      return pending.promise;
    },
  });
  t.onTestFinished(fixture.unmount);
  await settle();
  const first = fixture.state.start(fixture.state.jobs[0]);
  await fixture.state.start(fixture.state.jobs[0]);
  assert.equal(writes.length, 1);
  assert.equal(writes[0].version, job.version);
  assert.match(writes[0].request_id, /^[0-9a-f-]{36}$/);
  const run = { id: saved.runID, status: 'queued', started_at: '', hosts: [] };
  pending.resolve({ run });
  await first;
  assert.equal(fixture.state.execution.run.id, saved.runID);
  assert.equal(fixture.state.starting, false);
});
