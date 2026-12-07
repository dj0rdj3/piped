import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';
import { click, enter, submit } from '../../../support/dom.js';

test('sign-in renders errors, disables pending submissions, and clears credentials', async () => {
  const pending = deferred();
  const request = vi
    .fn()
    .mockRejectedValueOnce(new Error('<b>Invalid login</b>'))
    .mockReturnValueOnce(pending.promise);
  const view = await mountView('features/auth/LoginForm.vue', {
    props: { notice: 'Session expired.' },
    request,
  });
  assert.match(view.element.textContent, /Session expired/);
  await enter(view.element.querySelector('#username'), 'fixture');
  await enter(view.element.querySelector('#password'), 'fixture-password');
  await submit(view.element.querySelector('form'));
  assert.equal(
    view.element.querySelector('[role="alert"]').textContent.trim(),
    '<b>Invalid login</b>',
  );
  assert.equal(view.element.querySelector('b'), null);
  assert.equal(view.element.querySelector('#password').value, '');
  await enter(view.element.querySelector('#password'), 'replacement-password');
  await submit(view.element.querySelector('form'));
  assert.equal(view.element.querySelector('#username').disabled, true);
  assert.match(view.element.textContent, /Signing in/);
  pending.resolve({ user: { id: 1, username: 'fixture' }, development: false, updates: true });
  await settle();
  assert.deepEqual(view.events, [['authenticated', { id: 1, username: 'fixture' }, false, true]]);
  assert.equal(request.mock.calls[1][1].body.password, 'replacement-password');
  assert.equal(view.element.querySelector('#password').value, '');
});

test('user menu supports settings, logout, outside focus and Escape', async () => {
  const view = await mountView('features/auth/UserMenu.vue', {
    props: { user: { username: 'fixture' }, settingsActive: true },
  });
  const trigger = view.element.querySelector('[aria-label="User menu"]');
  await click(trigger);
  const settings = view.element.querySelector('a');
  settings.addEventListener('click', (event) => event.preventDefault(), { once: true });
  assert.equal(settings.getAttribute('aria-current'), 'page');
  settings.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
  await settle();
  assert.equal(view.events[0][0], 'navigate');
  assert.equal(view.events[0][2], '/settings');
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
  await click(trigger);
  await view.setProps({ loggingOut: true });
  assert.equal(view.element.querySelector('#user-menu button').disabled, true);
  assert.match(view.element.textContent, /Signing out/);
  await view.setProps({ loggingOut: false });
  await click(view.element.querySelector('#user-menu button'));
  assert.equal(view.events.at(-1)[0], 'logout');
  trigger.dispatchEvent(
    new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
  );
  await settle();
  assert.equal(document.activeElement, trigger);
  await click(trigger);
  trigger.dispatchEvent(
    new FocusEvent('focusout', { bubbles: true, relatedTarget: document.body }),
  );
  await settle();
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
  await click(trigger);
  document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
  await settle();
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
});
