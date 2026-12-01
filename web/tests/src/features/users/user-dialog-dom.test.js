import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView } from '../../../support/component.js';
import { enter, submit } from '../../../support/dom.js';
import { user } from '../../../support/resources.js';

for (const mode of ['create', 'password']) {
  test(`user ${mode} form validates confirmation and requires current credentials`, async () => {
    const request = vi
      .fn()
      .mockRejectedValueOnce(
        Object.assign(new Error('Reauthentication required.'), { status: 401 }),
      )
      .mockResolvedValue({});
    const view = await mountView('features/users/UserDialog.vue', {
      props: { mode, currentUser: user, target: { ...user, id: 2 } },
      request,
    });
    if (mode === 'create') {
      await enter(view.element.querySelector('#new-username'), 'new-fixture');
    }
    await enter(view.element.querySelector('#new-password'), 'new-fixture-password');
    await enter(view.element.querySelector('#confirm-password'), 'different-password');
    await submit(view.element.querySelector('form'));
    assert.equal(request.mock.calls.length, 0);
    assert.match(view.element.textContent, /Passwords do not match/);
    await enter(view.element.querySelector('#confirm-password'), 'new-fixture-password');
    await enter(view.element.querySelector('#current-password'), 'current-fixture-password');
    await submit(view.element.querySelector('form'));
    assert.deepEqual(view.events, [['auth-error']]);
    assert.equal(view.element.querySelector('#current-password').value, '');
    await enter(view.element.querySelector('#current-password'), 'current-fixture-password');
    await submit(view.element.querySelector('form'));
    assert.equal(request.mock.calls[1][1].body.current_password, 'current-fixture-password');
    assert.equal(request.mock.calls[1][1].body.password, 'new-fixture-password');
    assert.equal(view.events.at(-1)[0], 'saved');
  });
}
