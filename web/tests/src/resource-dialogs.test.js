import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView, settle } from '../support/component.js';
import { click, enter, submit } from '../support/dom.js';
import { user, resourceRequest } from '../support/resources.js';

for (const [component, label, props, endpoint, method] of [
  [
    'users/UsersPage',
    'Change password for second',
    { currentUser: user },
    '/users/2/password',
    'POST',
  ],
  ['api-keys/APIKeysPage', 'Revoke Fixture key', {}, '/api-keys/key-one', 'DELETE'],
  ['credentials/CredentialsPage', 'Rename Fixture key', {}, '/credentials/credential-one', 'PATCH'],
  ['hosts/HostsPage', 'Edit Fixture host', {}, '/hosts/host-one', 'PUT'],
  ['jobs/JobsPage', 'Edit Fixture job', { currentUserId: user.id }, '/jobs/job-one', 'PUT'],
  [
    'notifications/NotificationsPage',
    'Edit Fixture webhook',
    {},
    '/notifications/target-one',
    'PUT',
  ],
]) {
  test(`${component} opens its row editor and forwards reauthentication failures`, async () => {
    const view = await mountView(`features/${component}.vue`, {
      props,
      request: async (path, options) => {
        if (options?.method) {
          assert.equal(path, endpoint);
          assert.equal(options.method, method);
          throw Object.assign(new Error('Reauthentication required'), { status: 401 });
        }
        return resourceRequest(path);
      },
    });
    await click(view.element.querySelector(`[aria-label="${label}"]`));
    assert.equal(view.element.querySelector('dialog').open, true);
    for (const id of ['new-password', 'confirm-password', 'current-password', 'api-key-password']) {
      const input = view.element.querySelector('#' + id);
      if (input) {
        await enter(input, 'fixture-password');
      }
    }
    assert.equal(view.element.querySelector('form').checkValidity(), true);
    await submit(view.element.querySelector('form'));
    assert.match(view.element.textContent, /Reauthentication required/);
    assert.equal(view.events.at(-1)[0], 'auth-error');
  });
}

test('host tag filtering sends the selected tag to the list API', async () => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  const request = vi.fn(resourceRequest);
  const view = await mountView('features/hosts/HostsPage.vue', { request });
  await enter(view.element.querySelector('#host-tag-filter'), 'test', 'change');
  vi.advanceTimersByTime(200);
  await settle();
  assert.equal(
    new URL(request.mock.calls.at(-1)[0], location.origin).searchParams.get('tag'),
    'test',
  );
});

test('credential page opens import and public-key views and explains clipboard failures', async () => {
  const writeText = vi.fn().mockRejectedValue(new Error('Clipboard denied'));
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  const view = await mountView('features/credentials/CredentialsPage.vue', {
    request: resourceRequest,
  });
  await click(view.element.querySelector('[aria-label="Copy public key for Fixture key"]'));
  assert.match(view.element.textContent, /Could not copy the public key/);
  await click(view.element.querySelector('[aria-label="Show public key for Fixture key"]'));
  assert.equal(view.element.querySelector('[aria-label="Public key"]').readOnly, true);
  await click(
    [...view.element.querySelectorAll('dialog button')].find(
      (button) => button.textContent.trim() === 'Close',
    ),
  );
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Import key',
    ),
  );
  assert.ok(view.element.querySelector('#credential-private-key'));
});

test('backdrop wheel input scrolls a form dialog without dismissing it', async () => {
  const view = await mountView('components/ui/AppDialog.vue', {
    props: { title: 'Scrollable form', titleId: 'scroll-test-title' },
  });
  const dialog = view.element.querySelector('dialog');
  const wheel = new WheelEvent('wheel', { bubbles: true, cancelable: true, deltaY: 120 });
  dialog.dispatchEvent(wheel);
  assert.equal(wheel.defaultPrevented, true);
  assert.equal(dialog.scrollTop, 120);
  assert.equal(view.events.length, 0);
});
