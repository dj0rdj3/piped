import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';
import { click, enter, installTerminalLayout, submit } from '../../../support/dom.js';
import { user } from '../../../support/resources.js';

test('appearance settings preview changes, reject invalid sizes and render save outcomes', async () => {
  installTerminalLayout();
  const pending = deferred();
  const request = vi
    .fn()
    .mockReturnValueOnce(pending.promise)
    .mockRejectedValueOnce(new Error('Save failed'))
    .mockRejectedValueOnce(Object.assign(new Error('Expired'), { status: 401 }));
  const view = await mountView('features/settings/SettingsPage.vue', {
    props: { currentUser: user },
    request,
  });
  const save = view.element.querySelector('button[type="submit"]');
  assert.equal(save.disabled, true);
  await click(view.element.querySelector('input[value="violet"]'));
  await enter(view.element.querySelector('#terminal-font'), 'courier', 'change');
  await enter(view.element.querySelector('#terminal-font-size'), '9');
  assert.equal(save.disabled, true);
  await enter(view.element.querySelector('#terminal-font-size'), '16');
  assert.equal(
    view.element.querySelector('[aria-label="Terminal font preview"]').style.fontSize,
    '16px',
  );
  await submit(view.element.querySelector('form'));
  assert.match(save.textContent, /Saving/);
  assert.equal(view.element.querySelector('#terminal-font').disabled, true);
  const settings = { accent_color: 'violet', terminal_font: 'courier', terminal_font_size: 16 };
  assert.deepEqual(request.mock.calls[0][1].body, settings);
  pending.resolve({ settings });
  await settle();
  assert.deepEqual(view.events, [['saved', settings]]);
  assert.match(view.element.textContent, /Settings saved/);
  assert.equal(save.disabled, true);
  await enter(view.element.querySelector('#terminal-font-size'), '17');
  await submit(view.element.querySelector('form'));
  assert.match(view.element.textContent, /Save failed/);
  await submit(view.element.querySelector('form'));
  assert.equal(view.events.at(-1)[0], 'signed-out');
});
