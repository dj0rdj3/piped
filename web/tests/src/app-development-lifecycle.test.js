import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../support/component.js';
import { click } from '../support/dom.js';
import { user, resourceRequest } from '../support/resources.js';

test('logout before the development module finishes loading grants no tool authority', async (t) => {
  const module = deferred();
  const loading = deferred();
  const register = vi.fn(async () => () => {});
  vi.doMock('../../src/integrations/webmcp.ts', () => {
    loading.resolve();
    return module.promise;
  });
  t.onTestFinished(() => vi.doUnmock('../../src/integrations/webmcp.ts'));
  const view = await mountView('App.vue', {
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user, development: true };
      }
      if (path === '/auth/logout') {
        assert.equal(options.method, 'POST');
        return {};
      }
      return resourceRequest(path, options);
    },
  });
  assert.equal(view.element.querySelector('h1').textContent, 'Jobs');
  await loading.promise;
  await click(view.element.querySelector('[aria-label="User menu"]'));
  await click(view.element.querySelector('#user-menu button'));
  assert.equal(location.pathname, '/login');
  module.resolve({ registerWebMCP: register });
  await import('../../src/integrations/webmcp.ts');
  await settle();
  assert.equal(register.mock.calls.length, 0);
  assert.match(view.element.textContent, /Signed out/);
});
