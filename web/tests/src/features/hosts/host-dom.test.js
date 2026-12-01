import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView } from '../../../support/component.js';
import { check, click, enter, submit } from '../../../support/dom.js';
import { host, credential, resourceRequest } from '../../../support/resources.js';

for (const mode of ['create', 'edit']) {
  for (const authentication of ['password', 'key']) {
    test(`host ${mode} with ${authentication} submits the reviewed version and clears supplied secrets`, async () => {
      const request = vi.fn(async (path, options = {}) => {
        if (options.method) {
          assert.equal(path, mode === 'create' ? '/hosts' : '/hosts/host-one');
          assert.equal(options.method, mode === 'create' ? 'POST' : 'PUT');
          return { host: { ...host, version: mode === 'create' ? 1 : 3 } };
        }
        return resourceRequest(path, options);
      });
      const view = await mountView('features/hosts/HostDialog.vue', {
        props: {
          mode,
          target: mode === 'edit' ? { ...host, has_password: true, has_sudo_password: true } : null,
        },
        request,
      });
      for (const [id, value] of [
        ['host-name', 'Fixture'],
        ['host-address', '127.0.0.1'],
        ['host-port', '2222'],
        ['host-username', 'fixture'],
        ['host-tags', 'test, secure'],
      ]) {
        await enter(view.element.querySelector('#' + id), value);
      }
      await enter(view.element.querySelector('#host-authentication'), authentication, 'change');
      if (authentication === 'password') {
        await enter(view.element.querySelector('#host-password'), 'fixture-password');
      } else {
        await enter(view.element.querySelector('#host-credential'), credential.id, 'change');
      }
      const checkbox = (text) =>
        [...view.element.querySelectorAll('label')]
          .find((label) => label.textContent.trim() === text)
          .querySelector('input');
      await check(checkbox('Allow sudo'), true);
      const clearStored = mode === 'edit' && authentication === 'key';
      if (clearStored) {
        await check(checkbox('Remove stored sudo password'), true);
        assert.equal(view.element.querySelector('#host-sudo-password').disabled, true);
      } else {
        await enter(view.element.querySelector('#host-sudo-password'), 'fixture-sudo-password');
      }
      assert.equal(view.element.querySelector('form').checkValidity(), true);
      await submit(view.element.querySelector('form'));
      const writes = request.mock.calls.filter(([, options]) => options?.method);
      assert.equal(writes.length, 1);
      assert.deepEqual(writes[0][1].body, {
        version: mode === 'create' ? 0 : 2,
        name: 'Fixture',
        address: '127.0.0.1',
        port: 2222,
        username: 'fixture',
        tags: ['test', 'secure'],
        run_as_sudo: true,
        credential_id: authentication === 'key' ? credential.id : '',
        ...(authentication === 'password' ? { password: 'fixture-password' } : {}),
        sudo_password: clearStored ? '' : 'fixture-sudo-password',
      });
      if (authentication === 'password') {
        assert.equal(view.element.querySelector('#host-password').value, '');
      }
      assert.equal(view.element.querySelector('#host-sudo-password').value, '');
      assert.deepEqual(view.events, [['saved']]);
    });
  }
}

test('host credential loading can be retried without enabling an invalid choice', async () => {
  const request = vi
    .fn()
    .mockRejectedValueOnce(new Error('Keys unavailable'))
    .mockResolvedValue({ credentials: [] });
  const view = await mountView('features/hosts/HostDialog.vue', {
    props: { mode: 'create' },
    request,
  });
  await enter(view.element.querySelector('#host-authentication'), 'key', 'change');
  assert.equal(view.element.querySelector('#host-credential').disabled, true);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Retry',
    ),
  );
  assert.match(view.element.textContent, /Import or generate a key/);
});

test('expired credential choices request reauthentication', async () => {
  const view = await mountView('features/hosts/HostDialog.vue', {
    props: { mode: 'create' },
    request: async () => {
      throw Object.assign(new Error('Expired'), { status: 401 });
    },
  });
  assert.deepEqual(view.events, [['auth-error']]);
});
