import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { createApp } from 'vue';
import { api } from '../../src/lib/api.js';

vi.mock('vue', async (importOriginal) => {
  const actual = await importOriginal();
  return { ...actual, createApp: vi.fn(actual.createApp) };
});
vi.mock('../../src/lib/api.js', () => ({ api: vi.fn() }));

test('browser startup mounts the real app and presents sign-in for an unauthenticated session', async (t) => {
  document.body.innerHTML = '<div id="app"></div>';
  api.mockRejectedValue(Object.assign(new Error('Sign in required'), { status: 401 }));
  await import('../../src/main.js');
  const app = createApp.mock.results[0].value;
  t.onTestFinished(() => app.unmount());
  await vi.waitFor(() => {
    assert.ok(document.querySelector('form button[type="submit"]'));
  });
  assert.equal(createApp.mock.calls.length, 1);
  assert.equal(document.querySelector('#app').getAttribute('data-v-app'), '');
  assert.equal(document.querySelector('form button[type="submit"]').textContent.trim(), 'Sign in');
  assert.equal(window.location.pathname, '/login');
  assert.equal(document.title, 'Sign in - Piped');
});
