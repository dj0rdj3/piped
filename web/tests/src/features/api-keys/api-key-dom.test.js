import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';
import { click, enter, submit } from '../../../support/dom.js';

test('API key creation preserves scoped access and displays a copyable one-time token', async () => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  const pending = deferred();
  const request = vi.fn(() => pending.promise);
  const writeText = vi.fn().mockRejectedValueOnce(new Error('Denied')).mockResolvedValue(undefined);
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  const view = await mountView('features/api-keys/APIKeyDialog.vue', {
    props: { scopes: ['jobs:read', 'runs:write'] },
    request,
  });
  await enter(view.element.querySelector('#api-key-name'), 'Fixture');
  await submit(view.element.querySelector('form'));
  assert.match(view.element.textContent, /Select at least one scope/);
  assert.equal(request.mock.calls.length, 0);
  await click(view.element.querySelector('input[value="jobs:read"]'));
  await enter(view.element.querySelector('#api-key-expiry'), '24', 'change');
  await enter(view.element.querySelector('#api-key-password'), 'fixture-password');
  await submit(view.element.querySelector('form'));
  assert.match(view.element.textContent, /Saving/);
  assert.deepEqual(request.mock.calls[0][1].body, {
    name: 'Fixture',
    scopes: ['jobs:read'],
    expires_in_hours: 24,
    current_password: 'fixture-password',
  });
  pending.resolve({ token: 'piped_fixture_only' });
  await settle();
  const token = view.element.querySelector('[aria-label="New API key"]');
  assert.equal(token.value, 'piped_fixture_only');
  assert.equal(token.readOnly, true);
  token.focus();
  assert.equal(token.selectionEnd, token.value.length);
  await click(view.element.querySelector('[aria-label="Copy API key"]'));
  assert.match(view.element.textContent, /Could not copy/);
  await click(view.element.querySelector('[aria-label="Copy API key"]'));
  assert.match(view.element.textContent, /API key copied/);
  assert.equal(writeText.mock.calls[1][0], token.value);
  vi.advanceTimersByTime(2000);
  await settle();
  assert.equal(view.element.querySelector('[role="status"]'), null);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Close',
    ),
  );
  assert.equal(view.events.at(-1)[0], 'close');
});
