import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView } from '../../../support/component.js';
import { click, installTerminalLayout } from '../../../support/dom.js';
import { job, resourceRequest, user } from '../../../support/resources.js';

test('jobs start a versioned run, display history, and close execution dialogs cleanly', async () => {
  installTerminalLayout();
  const run = {
    id: 'run-one',
    status: 'succeeded',
    started_at: '2026-12-01T08:00:00Z',
    finished_at: '2026-12-01T08:01:00Z',
    hosts: [
      {
        host_id: 'host-one',
        name: 'Fixture host',
        status: 'succeeded',
        exit_code: 0,
        finished_at: '2026-12-01T08:01:00Z',
      },
    ],
  };
  const request = vi.fn(async (path, options) => {
    if (options?.method === 'POST') {
      return { run };
    }
    if (path.endsWith('/runs')) {
      return { runs: [run] };
    }
    if (path.startsWith('/runs/') && path.includes('/output')) {
      return { chunks: [], truncated: false };
    }
    if (path.startsWith('/runs/')) {
      return { run, host_keys: [] };
    }
    const result = await resourceRequest(path);
    return { ...result, jobs: [{ ...job, latest_run: run }] };
  });
  const view = await mountView('features/jobs/JobsPage.vue', {
    props: { currentUserId: user.id },
    request,
  });
  for (const label of ['Duplicate Fixture job', 'Edit Fixture job']) {
    await click(view.element.querySelector(`[aria-label="${label}"]`));
    assert.ok(view.element.querySelector('#job-name'));
    await click(view.element.querySelector('[aria-label="Close dialog"]'));
  }
  await click(view.element.querySelector('tbody td button'));
  assert.ok(view.element.querySelector('#job-name'));
  await click(view.element.querySelector('[aria-label="Close dialog"]'));
  for (const label of [
    'Open latest run for Fixture job',
    'Executions for Fixture job',
    'Run Fixture job',
  ]) {
    await click(view.element.querySelector(`[aria-label="${label}"]`));
    assert.match(view.element.textContent, /No output/);
    await click(view.element.querySelector('[aria-label="Close executions"]'));
    assert.equal(view.element.querySelector('dialog'), null);
  }
  const start = request.mock.calls.find(([path]) => path.endsWith('/run'));
  assert.equal(start[1].body.version, job.version);
  assert.match(start[1].body.request_id, /^[a-f0-9-]{36}$/);
  await view.setProps({ currentUserId: 2 });
});

test('failed job starts remain visible and expired run history requests sign out', async () => {
  const view = await mountView('features/jobs/JobsPage.vue', {
    props: { currentUserId: user.id },
    request: async (path, options) => {
      if (options?.method || path.endsWith('/runs')) {
        throw Object.assign(new Error('Run authorization expired'), { status: 401 });
      }
      return resourceRequest(path);
    },
  });
  await click(view.element.querySelector('[aria-label="Run Fixture job"]'));
  assert.match(view.element.textContent, /Run authorization expired/);
  assert.deepEqual(view.events, [['signed-out']]);
  await click(view.element.querySelector('[aria-label="Executions for Fixture job"]'));
  assert.deepEqual(view.events, [['signed-out'], ['signed-out']]);
});
