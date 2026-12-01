import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../support/component.js';
import { click, enter, installTerminalLayout } from '../support/dom.js';
import { user, resourceRequest } from '../support/resources.js';

async function sessionRequest(path, options = {}) {
  if (path === '/auth/me') {
    return { user: { ...user }, development: true };
  }
  if (path === '/auth/logout') {
    assert.equal(options.method, 'POST');
    return {};
  }
  return resourceRequest(path, options);
}

test('development tools open real forms, respect unsaved changes and lose access after logout', async (t) => {
  installTerminalLayout();
  const tools = new Map();
  const signals = [];
  document.modelContext = {
    registerTool(tool, options) {
      tools.set(tool.name, tool);
      signals.push(options.signal);
    },
  };
  t.onTestFinished(() => {
    delete document.modelContext;
  });
  const request = vi.fn(sessionRequest);
  const view = await mountView('App.vue', { request });
  await vi.waitFor(() => assert.equal(tools.size, 13));
  await tools.get('piped_open_page').execute({ page: 'users' });
  assert.equal(location.pathname, '/users');
  await tools.get('piped_open_credential_form').execute({ mode: 'import', name: 'Tool key' });
  assert.equal(view.element.querySelector('#credential-name').value, 'Tool key');
  await enter(view.element.querySelector('#credential-name'), 'Unsaved key');
  vi.spyOn(window, 'confirm').mockReturnValue(false);
  for (const [name, input] of [
    ['piped_open_page', { page: 'users' }],
    ['piped_open_credential_form', { mode: 'generate' }],
    ['piped_open_host_form', {}],
    ['piped_open_job_form', {}],
  ]) {
    await assert.rejects(tools.get(name).execute(input), /Navigation cancelled/);
    assert.equal(location.pathname, '/credentials');
  }
  vi.mocked(window.confirm).mockReturnValue(true);
  await tools.get('piped_open_host_form').execute({ name: 'Tool host' });
  assert.equal(view.element.querySelector('#host-name').value, 'Tool host');
  await tools.get('piped_open_job_form').execute({ name: 'Tool job' });
  assert.equal(view.element.querySelector('#job-name').value, 'Tool job');
  await tools.get('piped_open_page').execute({ page: 'users' });
  await click(view.element.querySelector('[aria-label="User menu"]'));
  await click(view.element.querySelector('#user-menu button'));
  assert.equal(location.pathname, '/login');
  assert.ok(signals.every((signal) => signal.aborted));
  await assert.rejects(tools.get('piped_list_users').execute({}), /Sign in required/);
});

test('failed development registration is reported and cannot prevent normal app use', async (t) => {
  document.modelContext = {
    registerTool() {
      throw new Error('Registration rejected');
    },
  };
  t.onTestFinished(() => {
    delete document.modelContext;
  });
  const warning = vi.spyOn(console, 'warn').mockImplementation(() => {});
  const view = await mountView('App.vue', {
    request: sessionRequest,
  });
  await vi.waitFor(() => assert.equal(warning.mock.calls.length, 1));
  assert.match(warning.mock.calls[0][0], /could not be registered/);
  assert.equal(view.element.querySelector('h1').textContent, 'Jobs');
});

test('logout cancels an unfinished development registration before any tools gain authority', async (t) => {
  const pending = deferred();
  const tools = [];
  document.modelContext = {
    registerTool(tool) {
      tools.push(tool);
      return pending.promise;
    },
  };
  t.onTestFinished(() => {
    delete document.modelContext;
  });
  const view = await mountView('App.vue', {
    request: sessionRequest,
  });
  await vi.waitFor(() => assert.equal(tools.length, 1));
  await click(view.element.querySelector('[aria-label="User menu"]'));
  await click(view.element.querySelector('#user-menu button'));
  pending.resolve();
  await settle();
  await assert.rejects(tools[0].execute({}), /Sign in required/);
  assert.equal(tools.length, 1);
});
