import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../support/component.js';
import { click, enter, submit } from '../support/dom.js';
import { user, resources, resourceRequest } from '../support/resources.js';

const pages = [
  [
    'users/UsersPage',
    'users',
    { currentUser: user },
    'Add user',
    'Remove second',
    '/users/2',
    { current_password: 'fixture-password' },
  ],
  [
    'api-keys/APIKeysPage',
    'keys',
    {},
    'Create API key',
    'Revoke Fixture key',
    '/api-keys/key-one',
    { current_password: 'fixture-password' },
  ],
  [
    'credentials/CredentialsPage',
    'credentials',
    {},
    'Generate key',
    'Remove Fixture key',
    '/credentials/credential-one',
    {},
  ],
  [
    'hosts/HostsPage',
    'hosts',
    {},
    'Add host',
    'Remove Fixture host',
    '/hosts/host-one',
    { version: 2 },
  ],
  [
    'jobs/JobsPage',
    'jobs',
    { currentUserId: user.id },
    'Add job',
    'Remove Fixture job',
    '/jobs/job-one',
    { version: 2 },
  ],
  [
    'notifications/NotificationsPage',
    'targets',
    {},
    'Add target',
    'Remove Fixture webhook',
    '/notifications/target-one',
    { version: 2 },
  ],
];

for (const [component, field, props, createLabel, deleteLabel, deletePath, deleteBody] of pages) {
  test(`${component} renders data, prevents unsafe self-removal and submits a confirmed deletion`, async () => {
    let rows = globalThis.structuredClone(resources[field]);
    const collection = deletePath.slice(0, deletePath.lastIndexOf('/'));
    const request = vi.fn(async (path, options = {}) => {
      if (options.method === 'DELETE') {
        assert.equal(path, deletePath);
        assert.deepEqual(options.body, deleteBody);
        rows = rows.filter(
          (row) => String(row.id) !== deletePath.slice(deletePath.lastIndexOf('/') + 1),
        );
        return {};
      }
      const result = await resourceRequest(path, options);
      if (new URL(path, location.origin).pathname === collection) {
        return { ...result, [field]: rows, page: { total: rows.length, matched: rows.length } };
      }
      return result;
    });
    const view = await mountView(`features/${component}.vue`, { props, request });
    assert.ok(view.element.querySelector('tbody tr'));
    assert.match(view.element.textContent, /Fixture|fixture/);
    await click(view.element.querySelector('[aria-label="Open navigation"]'));
    assert.equal(view.events[0][0], 'open-navigation');
    if (field === 'users') {
      assert.equal(view.element.querySelector('[aria-label="Remove fixture"]').disabled, true);
    }
    await click(view.element.querySelector(`[aria-label="${deleteLabel}"]`));
    assert.equal(view.element.querySelector('dialog').open, true);
    const password = view.element.querySelector('dialog input[type="password"]');
    if (password) {
      await enter(password, 'fixture-password');
    }
    await submit(view.element.querySelector('dialog form'));
    assert.equal(
      request.mock.calls.filter(([, options]) => options?.method === 'DELETE').length,
      1,
    );
    assert.equal(view.element.querySelector(`[aria-label="${deleteLabel}"]`), null);
    assert.equal(rows.length, resources[field].length - 1);
    assert.equal(view.element.querySelector('dialog'), null);
    assert.ok(view.element.querySelector('[role="status"]'));
    const create = [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === createLabel,
    );
    assert.ok(create, createLabel);
    await click(create);
    if (field === 'targets') {
      await click(view.element.querySelector('[role="menuitem"]'));
    }
    assert.equal(view.element.querySelector('dialog').open, true);
    const cancel = [...view.element.querySelectorAll('dialog button')].find(
      (button) => button.textContent.trim() === 'Cancel',
    );
    await click(cancel);
    assert.equal(view.element.querySelector('dialog'), null);
  });

  test(`${component} shows pending, failed, retried and filtered empty states`, async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const pending = deferred();
    let calls = 0;
    const view = await mountView(`features/${component}.vue`, {
      props,
      async request(path, options) {
        if (component.startsWith('jobs/') && path === '/hosts') {
          return resourceRequest(path, options);
        }
        const result = await resourceRequest(path, options);
        const url = new URL(path, location.origin);
        assert.equal(url.pathname, deletePath.slice(0, deletePath.lastIndexOf('/')));
        calls++;
        if (calls === 1) {
          return pending.promise;
        }
        assert.equal(url.searchParams.get('q'), calls === 2 ? '' : 'absent');
        return { ...result, [field]: [], page: { total: calls === 2 ? 0 : 4, matched: 0 } };
      },
    });
    assert.equal(view.element.querySelector('section').getAttribute('aria-busy'), 'true');
    pending.reject(new Error('Fixture server unavailable.'));
    await settle();
    assert.match(view.element.textContent, /Fixture server unavailable/);
    const retry = [...view.element.querySelectorAll('button')].find((button) =>
      /Retry/.test(button.textContent),
    );
    await click(retry);
    assert.match(view.element.textContent, /No /);
    await enter(view.element.querySelector('input[type="search"]'), 'absent');
    vi.advanceTimersByTime(200);
    await settle();
    assert.match(view.element.textContent, /No matching/);
    assert.match(view.element.textContent, /0 of 4/);
    assert.equal(calls, 3);
  });

  test(`${component} forwards expired list sessions to the app`, async () => {
    const view = await mountView(`features/${component}.vue`, {
      props,
      request: async () => {
        throw Object.assign(new Error('Expired'), { status: 401 });
      },
    });
    assert.equal(view.events[0][0], 'signed-out');
  });
}
