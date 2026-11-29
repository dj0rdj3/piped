import assert from 'node:assert/strict';
import test from 'node:test';
import { mountComponent } from '../../../test-support/component.js';

test('the user disclosure closes outside, restores focus on Escape, and removes its listener', async () => {
  const listeners = new Map();
  const fixture = await mountComponent('features/auth/UserMenu.vue', {
    props: { user: { username: 'admin' } },
    browser: {
      addEventListener(name, fn) {
        listeners.set(name, fn);
      },
      removeEventListener(name, fn) {
        assert.equal(listeners.get(name), fn);
        listeners.delete(name);
      },
    },
  });
  const { state } = fixture;
  const inside = {};
  state.container = { contains: (target) => target === inside };
  state.open = true;
  listeners.get('pointerdown')({ target: inside });
  assert.equal(state.open, true);
  listeners.get('pointerdown')({ target: {} });
  assert.equal(state.open, false);
  state.open = true;
  let focused = false;
  let prevented = false;
  let stopped = false;
  state.trigger = { focus: () => (focused = true) };
  state.escape({
    key: 'Escape',
    preventDefault: () => (prevented = true),
    stopPropagation: () => (stopped = true),
  });
  assert.equal(state.open, false);
  assert.equal(focused && prevented && stopped, true);
  fixture.unmount();
  assert.equal(listeners.size, 0);
});
