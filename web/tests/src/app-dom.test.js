import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../support/component.js';
import { registerUnsavedChanges } from '../../src/lib/unsaved-changes.ts';
import { click, enter, installTerminalLayout, submit } from '../support/dom.js';
import { user, job, resourceRequest } from '../support/resources.js';

test('mobile navigation can be dismissed on unknown and Jobs routes, and the brand returns home', async () => {
  window.history.replaceState(null, '', '/missing');
  const view = await mountView('App.vue', {
    request: async (path, options) =>
      path === '/auth/me' ? { user } : resourceRequest(path, options),
  });
  const drawer = view.element.querySelector('aside');
  await click(view.element.querySelector('[aria-label="Open navigation"]'));
  assert.equal(drawer.classList.contains('visible'), true);
  const backdrop = [...view.element.firstElementChild.children].find(
    (element) => element.classList.contains('fixed') && element.tagName === 'DIV',
  );
  await click(backdrop);
  assert.equal(drawer.classList.contains('visible'), false);
  await click(view.element.querySelector('[aria-label="Piped home"]'));
  assert.equal(location.pathname, '/jobs');
  await click(view.element.querySelector('[aria-label="Open navigation"]'));
  assert.equal(drawer.classList.contains('visible'), true);
  await click(view.element.querySelector('nav a[href="/jobs"]'));
  assert.equal(drawer.classList.contains('visible'), false);
  assert.equal(document.title, 'Jobs - Piped');
});

test('navigation modifiers, unsaved drafts and repeated logout cannot cause unintended actions', async (t) => {
  const browser = window;
  const pending = deferred();
  const writes = [];
  const fixture = await mountComponent('App.vue', {
    browser: {
      location: browser.location,
      history: browser.history,
      addEventListener: browser.addEventListener.bind(browser),
      removeEventListener: browser.removeEventListener.bind(browser),
    },
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user };
      }
      assert.equal(path, '/auth/logout');
      assert.equal(options.method, 'POST');
      writes.push(path);
      return pending.promise;
    },
  });
  t.onTestFinished(fixture.unmount);
  await settle();
  const preventDefault = vi.fn();
  fixture.state.navigate(
    { button: 0, defaultPrevented: false, ctrlKey: true, preventDefault },
    '/hosts',
  );
  assert.equal(preventDefault.mock.calls.length, 0);
  assert.equal(browser.location.pathname, '/jobs');
  const stopGuard = registerUnsavedChanges(() => true, browser);
  t.onTestFinished(stopGuard);
  vi.spyOn(browser, 'confirm').mockReturnValue(false);
  await fixture.state.logout();
  assert.equal(writes.length, 0);
  assert.equal(fixture.state.user.id, user.id);
  stopGuard();
  const loggingOut = fixture.state.logout();
  await fixture.state.logout();
  assert.equal(writes.length, 1);
  pending.resolve({});
  await loggingOut;
  assert.equal(fixture.state.user, null);
  assert.equal(browser.location.pathname, '/login');
});

for (const settings of [
  undefined,
  { accent_color: 'violet', terminal_font: 'courier', terminal_font_size: 16 },
]) {
  test(`execution terminals inherit ${settings ? 'saved' : 'default'} account typography and retain only public selection IDs`, async () => {
    installTerminalLayout();
    const savedJob = { ...job, id: 'a'.repeat(32) };
    const run = {
      id: 'b'.repeat(32),
      finished_at: '2026-12-01T08:01:00Z',
      status: 'succeeded',
      hosts: [
        {
          host_id: 'c'.repeat(32),
          name: 'Fixture host',
          status: 'succeeded',
          exit_code: 0,
          finished_at: '2026-12-01T08:01:00Z',
        },
      ],
    };
    const view = await mountView('App.vue', {
      request: async (path, options) => {
        if (path === '/auth/me') {
          return { user: { ...user, settings } };
        }
        if (path.startsWith('/jobs?')) {
          return { jobs: [savedJob], page: { total: 1, matched: 1 } };
        }
        if (path === `/jobs/${savedJob.id}/runs`) {
          return { runs: [run] };
        }
        if (path === `/runs/${run.id}`) {
          return { run, host_keys: [] };
        }
        if (path.includes('/output')) {
          return { chunks: [], truncated: false };
        }
        return resourceRequest(path, options);
      },
    });
    await click(view.element.querySelector('[aria-label="Executions for Fixture job"]'));
    const terminal = view.element.querySelector('[aria-label="Host terminal output"]');
    assert.equal(terminal.style.fontSize, settings ? '16px' : '12px');
    assert.match(terminal.style.fontFamily, settings ? /Courier New/ : /ui-monospace/);
    assert.deepEqual(JSON.parse(window.localStorage.getItem(`piped.execution-view.${user.id}`)), {
      jobID: savedJob.id,
      runID: run.id,
      hostID: run.hosts[0].host_id,
    });
  });
}

test('startup errors can be retried, authenticated routes render and logout errors remain visible', async () => {
  installTerminalLayout();
  window.history.replaceState(null, '', '/missing');
  const pending = deferred();
  let logout = 0;
  const request = vi.fn(async (path, options) => {
    if (path === '/auth/me') {
      return pending.promise;
    }
    if (path === '/auth/logout' && logout++ === 0) {
      throw new Error('Logout unavailable');
    }
    if (path === '/plugins') {
      return { plugins: [] };
    }
    return resourceRequest(path, options);
  });
  const view = await mountView('App.vue', { request });
  assert.match(view.element.textContent, /Loading/);
  pending.reject(new Error('Connection unavailable'));
  await settle();
  assert.match(view.element.textContent, /Could not open Piped/);
  request.mockImplementation(async (path, options) => {
    if (path === '/auth/me') {
      return { user };
    }
    if (path === '/auth/logout') {
      assert.equal(options.method, 'POST');
      if (logout++ === 0) {
        throw new Error('Logout unavailable');
      }
      return {};
    }
    if (path === '/plugins') {
      return { plugins: [] };
    }
    return resourceRequest(path, options);
  });
  await click(view.element.querySelector('button'));
  assert.match(view.element.textContent, /Page not found/);
  const link = view.element.querySelector('main a');
  await click(link);
  assert.equal(location.pathname, '/jobs');
  for (const path of [
    '/hosts',
    '/credentials',
    '/notifications',
    '/users',
    '/api-keys',
    '/plugins',
  ]) {
    await click(view.element.querySelector(`nav a[href="${path}"]`));
    assert.equal(location.pathname, path);
    assert.equal(
      view.element.querySelector('nav [aria-current="page"]').getAttribute('href'),
      path,
    );
    await click(view.element.querySelector('[aria-label="Open navigation"]'));
    await click(view.element.querySelector('[aria-label="Close navigation"]'));
  }
  const toggle = view.element.querySelector('[aria-label="Open navigation"]');
  await click(toggle);
  assert.match(view.element.querySelector('aside').className, /visible translate-x-0/);
  await click(view.element.querySelector('[aria-label="Close navigation"]'));
  await click(view.element.querySelector('[aria-label="User menu"]'));
  await click(view.element.querySelector('#user-menu a'));
  assert.equal(location.pathname, '/settings');
  await click(view.element.querySelector('[aria-label="User menu"]'));
  await click(view.element.querySelector('#user-menu button'));
  assert.match(view.element.textContent, /Logout unavailable/);
  await click(view.element.querySelector('#user-menu button'));
  assert.equal(location.pathname, '/login');
  assert.match(view.element.textContent, /Signed out/);
});

for (const path of [
  '/hosts',
  '/jobs',
  '/credentials',
  '/notifications',
  '/users',
  '/api-keys',
  '/plugins',
]) {
  test(`an expired ${path} list session signs the app out with a visible notice`, async () => {
    window.history.replaceState(null, '', path);
    const view = await mountView('App.vue', {
      request: async (resource) => {
        if (resource === '/auth/me') {
          return { user };
        }
        if (resource === '/runtime') {
          return resourceRequest(resource, {});
        }
        throw Object.assign(new Error('Expired'), { status: 401 });
      },
    });
    assert.equal(location.pathname, '/login');
    assert.match(view.element.textContent, /Session expired. Sign in again/);
  });
}

test('saved settings update the authenticated app and expired writes revoke the session', async () => {
  installTerminalLayout();
  window.history.replaceState(null, '', '/settings');
  let writes = 0;
  const view = await mountView('App.vue', {
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user: { ...user } };
      }
      if (path === '/runtime') {
        return resourceRequest(path, options);
      }
      assert.equal(path, '/settings');
      assert.equal(options.method, 'PUT');
      if (++writes === 1) {
        return { settings: options.body };
      }
      throw Object.assign(new Error('Expired'), { status: 401 });
    },
  });
  await click(view.element.querySelector('[aria-label="Open navigation"]'));
  await click(view.element.querySelector('[aria-label="Close navigation"]'));
  await click(view.element.querySelector('input[value="violet"]'));
  await submit(view.element.querySelector('form'));
  assert.equal(view.element.firstElementChild.dataset.accent, 'violet');
  await click(view.element.querySelector('input[value="sky"]'));
  await submit(view.element.querySelector('form'));
  assert.equal(location.pathname, '/login');
});

test('expired startup sessions show sign-in and successful login restores the requested page', async () => {
  window.history.replaceState(null, '', '/hosts');
  const request = vi.fn(async (path, options) => {
    if (path === '/auth/me') {
      throw Object.assign(new Error('Expired'), { status: 401 });
    }
    if (path === '/auth/login') {
      return { user, development: true };
    }
    return resourceRequest(path, options);
  });
  const view = await mountView('App.vue', { request });
  assert.equal(location.pathname, '/login');
  await enter(view.element.querySelector('#username'), 'fixture');
  await enter(view.element.querySelector('#password'), 'fixture-password');
  await submit(view.element.querySelector('form'));
  assert.equal(location.pathname, '/hosts');
  assert.equal(document.title, 'Hosts - Piped');
  assert.equal(view.element.querySelector('h1').textContent, 'Hosts');
});

test('storage warning session expiry signs the app out without exposing capacity internals', async () => {
  const view = await mountView('App.vue', {
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user };
      }
      if (path === '/runtime') {
        throw Object.assign(new Error('private path'), { status: 401 });
      }
      return resourceRequest(path, options);
    },
  });
  assert.equal(location.pathname, '/login');
  assert.match(view.element.textContent, /Session expired. Sign in again/);
  assert.doesNotMatch(view.element.textContent, /private path/);
});
