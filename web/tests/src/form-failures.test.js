import assert from 'node:assert/strict';
import { test } from 'vitest';
import { deferred, mountView, settle } from '../support/component.js';
import { enter, submit } from '../support/dom.js';
import { user, host, job, target, credential, resourceRequest } from '../support/resources.js';

for (const [component, props, event, endpoint, method] of [
  [
    'users/UserDialog',
    { mode: 'password', currentUser: user, target: user },
    'auth-error',
    '/users/1/password',
    'POST',
  ],
  ['hosts/HostDialog', { mode: 'edit', target: host }, 'auth-error', '/hosts/host-one', 'PUT'],
  [
    'credentials/CredentialDialog',
    { mode: 'rename', target: credential },
    'auth-error',
    '/credentials/credential-one',
    'PATCH',
  ],
  [
    'notifications/WebhookDialog',
    { mode: 'edit', target },
    'auth-error',
    '/notifications/target-one',
    'PUT',
  ],
  ['jobs/JobDialog', { mode: 'edit', target: job }, 'auth-error', '/jobs/job-one', 'PUT'],
]) {
  for (const late of ['success', 'failure']) {
    test(`${component} reports authorization failures, prevents duplicate writes and ignores late ${late}`, async () => {
      const pending = deferred();
      let writes = 0;
      const view = await mountView(`features/${component}.vue`, {
        props,
        request: async (path, options) => {
          if (!options?.method) {
            return resourceRequest(path);
          }
          assert.equal(path, endpoint);
          assert.equal(options.method, method);
          if (++writes === 1) {
            throw Object.assign(new Error('Fixture authorization expired'), { status: 401 });
          }
          return pending.promise;
        },
      });
      if (component === 'users/UserDialog') {
        for (const id of ['new-password', 'confirm-password', 'current-password']) {
          await enter(view.element.querySelector('#' + id), 'fixture-password');
        }
      }
      assert.equal(
        view.element.querySelector('form').checkValidity(),
        true,
        'Exercise a valid form so only authorization is faulty.',
      );
      await submit(view.element.querySelector('form'));
      assert.match(view.element.textContent, /Fixture authorization expired/);
      assert.equal(view.events[0][0], event);
      if (component === 'users/UserDialog') {
        await enter(view.element.querySelector('#current-password'), 'fixture-password');
      }
      await submit(view.element.querySelector('form'));
      await submit(view.element.querySelector('form'));
      assert.equal(writes, 2);
      assert.equal(view.element.querySelector('button[type="submit"]').disabled, true);
      view.unmount();
      if (late === 'success') {
        pending.resolve({});
      } else {
        pending.reject(Object.assign(new Error('Stale failure'), { status: 401 }));
      }
      await settle();
      assert.deepEqual(view.events, [[event]]);
    });
  }
}

test('updating your password through the page signs out instead of retaining a session', async () => {
  const view = await mountView('features/users/UsersPage.vue', {
    props: { currentUser: user },
    request: async (path, options = {}) => {
      if (options.method) {
        assert.equal(path, '/users/1/password');
        assert.equal(options.method, 'POST');
        assert.deepEqual(options.body, {
          password: 'fixture-password',
          current_password: 'fixture-password',
        });
        return {};
      }
      return resourceRequest(path, options);
    },
  });
  view.element.querySelector('[aria-label="Change password for fixture"]').click();
  await settle();
  for (const id of ['new-password', 'confirm-password', 'current-password']) {
    await enter(view.element.querySelector('#' + id), 'fixture-password');
  }
  await submit(view.element.querySelector('form'));
  assert.deepEqual(view.events, [['signed-out', 'Password updated. Sign in again.']]);
});
