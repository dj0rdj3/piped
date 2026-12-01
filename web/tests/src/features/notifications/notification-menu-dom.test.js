import assert from 'node:assert/strict';
import { test } from 'vitest';
import { mountView, settle } from '../../../support/component.js';
import { click } from '../../../support/dom.js';
import { resourceRequest } from '../../../support/resources.js';

test('notification add menu wraps keyboard focus and restores focus on Escape', async () => {
  const view = await mountView('features/notifications/NotificationsPage.vue', {
    request: resourceRequest,
  });
  const trigger = view.element.querySelector('[aria-haspopup="menu"]');
  for (const key of ['ArrowDown', 'ArrowUp']) {
    trigger.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }));
    await settle();
    const item = view.element.querySelector('[role="menuitem"]');
    assert.equal(document.activeElement, item);
    for (const movement of ['ArrowDown', 'ArrowUp', 'Home', 'End', 'a']) {
      item.dispatchEvent(
        new KeyboardEvent('keydown', { key: movement, bubbles: true, cancelable: true }),
      );
      assert.equal(document.activeElement, item);
    }
    item.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    );
    await settle();
    assert.equal(document.activeElement, trigger);
    assert.equal(trigger.getAttribute('aria-expanded'), 'false');
  }
  await click(trigger);
  document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
  await settle();
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
});
