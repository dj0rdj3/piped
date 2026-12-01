import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView } from '../../../support/component.js';
import { check, click, enter, submit } from '../../../support/dom.js';
import { target } from '../../../support/resources.js';

for (const mode of ['create', 'edit']) {
  test(`webhook ${mode} form rejects invalid headers and preserves omitted stored secrets`, async () => {
    const request = vi.fn().mockResolvedValue({});
    const view = await mountView('features/notifications/WebhookDialog.vue', {
      props: { mode, target: mode === 'edit' ? { ...target, default_enabled: false } : null },
      request,
    });
    await enter(view.element.querySelector('#notification-name'), 'Fixture');
    await enter(view.element.querySelector('#notification-url'), 'https://example.invalid/hook');
    await enter(view.element.querySelector('#notification-headers'), '{"Authorization":7}');
    await submit(view.element.querySelector('form'));
    assert.match(view.element.textContent, /Headers must be a JSON object with string values/);
    assert.equal(request.mock.calls.length, 0);
    await enter(view.element.querySelector('#notification-headers'), '{"X-Fixture":"test"}');
    await enter(view.element.querySelector('#notification-method'), 'PUT', 'change');
    await enter(view.element.querySelector('#notification-format'), 'text/plain', 'change');
    await enter(view.element.querySelector('#notification-body'), '$job: $status');
    const checkbox = (text) =>
      [...view.element.querySelectorAll('label')]
        .find((label) => label.textContent.trim() === text)
        .querySelector('input');
    await check(checkbox('Enabled'), false);
    await check(checkbox('On by default for new jobs'), true);
    await click(
      [...view.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === 'Add secret',
      ),
    );
    const secretNumber = mode === 'edit' ? 2 : 1;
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
    assert.equal(view.element.querySelector('form').checkValidity(), true);
    await submit(view.element.querySelector('form'));
    assert.equal(
      request.mock.calls[0][0],
      mode === 'edit' ? '/notifications/target-one' : '/notifications',
    );
    assert.equal(request.mock.calls[0][1].method, mode === 'create' ? 'POST' : 'PUT');
    assert.equal(request.mock.calls[0][1].body.enabled, false);
    assert.equal(request.mock.calls[0][1].body.default_enabled, true);
    assert.deepEqual(request.mock.calls[0][1].body.endpoint, {
      url: 'https://example.invalid/hook',
      headers: { 'X-Fixture': 'test' },
    });
    assert.deepEqual(request.mock.calls[0][1].body.secrets, [
      ...(mode === 'edit' ? [{ name: 'TOKEN' }] : []),
      { name: 'DEPLOY_TOKEN', value: 'fixture-new-secret' },
    ]);
    assert.equal(view.events[0][0], 'saved');
    assert.equal(
      view.element.querySelector(`[aria-label="Secret ${secretNumber} value"]`).value,
      '',
    );
    assert.equal(
      view.element.querySelectorAll('input[type="password"]').length,
      mode === 'edit' ? 2 : 1,
    );
  });
}
