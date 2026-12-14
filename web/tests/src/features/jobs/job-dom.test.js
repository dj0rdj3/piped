import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView, settle } from '../../../support/component.js';
import { check, click, enter, submit } from '../../../support/dom.js';
import { host, job, resourceRequest } from '../../../support/resources.js';

for (const mode of ['create', 'edit', 'duplicate']) {
  test(`job ${mode} form enforces script size and submits explicit host selections`, async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const second = { ...host, id: 'host-two', name: 'Second host' };
    const request = vi.fn(async (path, options = {}) => {
      if (options.method) {
        assert.equal(path, mode === 'edit' ? '/jobs/job-one' : '/jobs');
        assert.equal(options.method, mode === 'edit' ? 'PUT' : 'POST');
        if (mode === 'duplicate') {
          assert.deepEqual(options.body.copy_from, { id: 'job-one', version: 2 });
        }
        return { job: { ...job, version: mode === 'edit' ? 3 : 1 } };
      }
      return path === '/hosts'
        ? { hosts: [host, second], tags: ['test'] }
        : resourceRequest(path, options);
    });
    const view = await mountView('features/jobs/JobDialog.vue', {
      props: { mode, target: mode === 'create' ? null : job },
      request,
    });
    await enter(view.element.querySelector('#job-name'), 'Fixture draft');
    await enter(view.element.querySelector('#job-script'), 'x'.repeat(65537));
    assert.equal(view.element.querySelector('#job-script').getAttribute('aria-invalid'), 'true');
    assert.equal(view.element.querySelector('button[type="submit"]').disabled, true);
    await enter(view.element.querySelector('#job-script'), 'printf fixture');
    await click(
      [...view.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === 'Add secret',
      ),
    );
    const secretNumber = mode === 'create' ? 1 : 2;
    await enter(
      view.element.querySelector(`[aria-label="Secret ${secretNumber} name"]`),
      'DEPLOY_TOKEN',
    );
    await enter(
      view.element.querySelector(`[aria-label="Secret ${secretNumber} value"]`),
      'fixture-new-secret',
    );
    await click(
      [...view.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === 'Add secret',
      ),
    );
    await enter(
      view.element.querySelector(`[aria-label="Secret ${secretNumber + 1} name"]`),
      'DROP_ME',
    );
    await enter(
      view.element.querySelector(`[aria-label="Secret ${secretNumber + 1} value"]`),
      'not-to-save',
    );
    await click(view.element.querySelector('[aria-label="Remove secret DROP_ME"]'));
    await enter(view.element.querySelector('#job-cron'), '0 2 * * *');
    vi.advanceTimersByTime(300);
    await settle();
    assert.match(view.element.textContent, /Schedule preview/);
    if (mode === 'duplicate') {
      assert.match(view.element.textContent, /Existing secret values will be copied securely/);
    }
    await click(view.element.querySelector('[aria-label="Target tag test"]'));
    assert.match(view.element.textContent, /Included via tag/);
    await click(view.element.querySelector('[aria-label="Select Second host"]'));
    assert.match(view.element.textContent, /Excluded from tag/);
    await click(view.element.querySelector('[aria-label="Target tag test"]'));
    const deselectAll = [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Deselect all',
    );
    assert.ok(deselectAll, 'Clicking a partial tag must restore every member.');
    await click(deselectAll);
    const selectAll = [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Select all',
    );
    await click(selectAll);
    assert.equal(view.element.querySelector('[aria-label="Select Second host"]').checked, true);
    await click(view.element.querySelector('[aria-label="Move Second host up"]'));
    assert.equal(view.element.querySelector('[aria-label="Move Second host up"]').disabled, true);
    await click(view.element.querySelector('[aria-label="Move Second host down"]'));
    await click(view.element.querySelector('[aria-label="Move Second host up"]'));
    for (const [text, value] of [
      ['Run on schedule', true],
      ['Use sudo', true],
      ['Stop other hosts on failure or cancellation', false],
    ]) {
      const label = [...view.element.querySelectorAll('label')].find(
        (label) => label.textContent.trim() === text,
      );
      await check(label.querySelector('input'), value);
    }
    await click(view.element.querySelector('input[value="target-one"]'));
    await enter(view.element.querySelector('[aria-label="Find hosts or tags"]'), 'absent');
    assert.match(view.element.textContent, /No matching hosts or tags/);
    await enter(view.element.querySelector('[aria-label="Find hosts or tags"]'), '');
    await enter(view.element.querySelector('#job-execution-mode'), 'parallel', 'change');
    await submit(view.element.querySelector('form'));
    const [, options] = request.mock.calls.find(([, options]) => options?.method);
    assert.equal(options.body.name, 'Fixture draft');
    assert.equal(options.body.execution_mode, 'parallel');
    assert.equal(options.body.run_as_sudo, true);
    assert.equal(options.body.stop_on_failure, false);
    assert.deepEqual(options.body.schedule, { enabled: true, cron: '0 2 * * *' });
    assert.deepEqual(options.body.notification_target_ids, mode === 'create' ? [] : ['target-one']);
    assert.deepEqual(options.body.host_ids, [second.id, host.id]);
    assert.deepEqual(options.body.secrets, [
      ...(mode === 'create' ? [] : [{ name: 'TOKEN' }]),
      { name: 'DEPLOY_TOKEN', value: 'fixture-new-secret' },
    ]);
    assert.equal(
      view.element.querySelector(`[aria-label="Secret ${secretNumber} value"]`).value,
      '',
    );
    assert.equal(view.events.at(-1)[0], 'saved');
  });
}

test('job choices recover through their Retry controls', async () => {
  const failures = new Set(['/hosts', '/notifications']);
  const view = await mountView('features/jobs/JobDialog.vue', {
    props: { mode: 'create' },
    request: async (path) => {
      if (failures.delete(path)) {
        throw new Error('Choices unavailable');
      }
      return resourceRequest(path);
    },
  });
  assert.match(view.element.textContent, /Choices unavailable/);
  assert.equal(view.element.querySelector('button[type="submit"]').disabled, true);
  for (const button of [...view.element.querySelectorAll('button')].filter(
    (button) => button.textContent.trim() === 'Retry',
  )) {
    await click(button);
  }
  assert.ok(view.element.querySelector('[aria-label="Select Fixture host"]'));
  assert.doesNotMatch(view.element.textContent, /Choices unavailable/);
});

test('expired job choices request reauthentication for both resources', async () => {
  const view = await mountView('features/jobs/JobDialog.vue', {
    props: { mode: 'create' },
    request: async () => {
      throw Object.assign(new Error('Expired'), { status: 401 });
    },
  });
  assert.deepEqual(view.events, [['auth-error'], ['auth-error']]);
});

test('empty jobs show a Hosts warning, remain editable, and cannot enable scheduling', async () => {
  const writes = [];
  const view = await mountView('features/jobs/JobDialog.vue', {
    props: {
      mode: 'edit',
      target: {
        ...job,
        host_ids: [],
        host_tags: [],
        schedule: { cron: '* * * * *', enabled: false },
      },
    },
    request(path, options = {}) {
      if (options.method) {
        writes.push(options.body);
        return { job };
      }
      return resourceRequest(path, options);
    },
  });
  const warning = view.element.querySelector('legend [role="img"]');
  assert.match(warning.getAttribute('aria-label'), /No hosts.*disabled/);
  assert.match(warning.querySelector('title').textContent, /scheduling are disabled/);
  const schedule = [...view.element.querySelectorAll('input[type="checkbox"]')].find((input) =>
    input.parentElement.textContent.includes('Run on schedule'),
  );
  assert.equal(schedule.disabled, true);
  assert.equal(view.element.querySelector('button[type="submit"]').disabled, false);
  await submit(view.element.querySelector('form'));
  assert.deepEqual(writes[0].host_ids, []);
  assert.equal(writes[0].schedule.enabled, false);
  view.unmount();
});

test('jobs list warns for missing targets and disables Run until refreshed targets return', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  let available = [];
  const writes = [];
  const tagged = {
    ...job,
    host_ids: ['deleted'],
    host_tags: ['test'],
    excluded_host_ids: [],
    schedule: { cron: '* * * * *', enabled: false },
  };
  const view = await mountView('features/jobs/JobsPage.vue', {
    props: { currentUserId: 1 },
    request(path, options = {}) {
      if (options.method) {
        writes.push(path);
        return { run: { id: 'fixture', hosts: [] } };
      }
      if (path === '/hosts') {
        return { hosts: available };
      }
      if (path.startsWith('/jobs')) {
        return { jobs: [tagged], total: 1, next_cursor: '' };
      }
      return resourceRequest(path, options);
    },
  });
  const run = () => view.element.querySelector(`[aria-label="Run ${job.name}"]`);
  assert.equal(run().disabled, true);
  assert.match(
    view.element.querySelector('td [role="img"]').getAttribute('aria-label'),
    /No hosts/,
  );
  await click(run());
  assert.deepEqual(writes, []);
  available = [host];
  await vi.advanceTimersByTimeAsync(10000);
  await settle();
  assert.equal(run().disabled, false);
  assert.equal(view.element.querySelector('td [role="img"]'), null);
  view.unmount();
  vi.useRealTimers();
});

test('Notify only on fail persists, inherits on copy, and can be disabled', async () => {
  for (const mode of ['create', 'edit', 'duplicate']) {
    const writes = [];
    const request = async (path, options = {}) => {
      if (options.method) {
        writes.push(options.body);
        return { job };
      }
      return resourceRequest(path, options);
    };
    const view = await mountView('features/jobs/JobDialog.vue', {
      props: {
        mode,
        target: mode === 'create' ? null : { ...job, notification_policy: 'non_success' },
      },
      request,
    });
    const control = [...view.element.querySelectorAll('label')]
      .find((label) => label.textContent.trim() === 'Notify only on fail')
      .querySelector('input');
    assert.equal(control.checked, mode !== 'create');
    if (mode === 'create') {
      await enter(view.element.querySelector('#job-name'), 'Failure alerts');
      await enter(view.element.querySelector('#job-script'), 'true');
      await click(view.element.querySelector('[aria-label="Select Fixture host"]'));
      await click(control);
    }
    await submit(view.element.querySelector('form'));
    assert.equal(writes[0].notification_policy, 'non_success');
    await click(control);
    await submit(view.element.querySelector('form'));
    assert.equal(writes[1].notification_policy, 'always');
    view.unmount();
  }
});
