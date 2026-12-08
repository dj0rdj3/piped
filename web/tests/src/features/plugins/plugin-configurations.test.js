import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../../../support/component.js';
import { registerUnsavedChanges } from '../../../../src/lib/unsaved-changes.ts';
import { click, enter, submit } from '../../../support/dom.js';

const plugin = { manifest: { id: 'fixture', name: 'Fixture' }, configuration_name: 'Default' };
const lab = { ...plugin, configuration_id: 'config-lab', configuration_name: 'Lab' };

test('named configurations list, switch, create and remove through their base package', async () => {
  const operations = [];
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin },
    request: (path, options) => {
      operations.push({ path, method: options.method, body: options.body });
      if (!options.method) {
        return { configurations: [plugin] };
      }
      if (options.method === 'POST') {
        return lab;
      }
      return null;
    },
  });
  assert.match(fixture.element.textContent, /Default/);
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Add configuration',
    ),
  );
  await enter(fixture.element.querySelector('#plugin-configuration-name'), 'Lab');
  await submit(fixture.element.querySelector('form'));
  assert.deepEqual(operations[1], {
    path: '/plugins/fixture/configurations',
    method: 'POST',
    body: { name: 'Lab' },
  });
  assert.deepEqual(fixture.events, [['select', lab, { created: true }]]);
  await fixture.setProps({ plugin: lab });
  const selector = fixture.element.querySelector('select');
  selector.value = 'fixture';
  selector.dispatchEvent(new Event('change', { bubbles: true }));
  await settle();
  assert.deepEqual(fixture.events.at(-1), ['select', plugin]);
  vi.stubGlobal('confirm', () => true);
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Remove',
    ),
  );
  assert.deepEqual(operations.at(-1), {
    path: '/plugins/fixture/configurations/config-lab',
    method: 'DELETE',
    body: undefined,
  });
  assert.deepEqual(fixture.events.at(-1), ['select', plugin]);
});

test('configuration navigation respects dirty forms and remove confirmation', async () => {
  const confirm = vi.fn(() => false);
  const fixture = await mountComponent('features/plugins/PluginConfigurations.vue', {
    props: { plugin: lab },
    browser: { confirm },
    request: () => ({ configurations: [plugin, lab] }),
  });
  await settle();
  const stop = registerUnsavedChanges(() => true, window);
  const target = { value: 'fixture' };
  fixture.state.select({ target });
  assert.equal(target.value, 'config-lab');
  await fixture.state.create();
  await fixture.state.remove();
  assert.deepEqual(fixture.events, []);
  stop();
  await fixture.state.remove();
  assert.match(confirm.mock.calls.at(-1)[0], /Imported hosts will be kept/);
  fixture.unmount();
});

test('configuration operations handle errors, busy calls, and late unmounted results', async () => {
  for (const status of [400, 401]) {
    const fixture = await mountComponent('features/plugins/PluginConfigurations.vue', {
      props: { plugin },
      request: () => {
        throw Object.assign(new Error('Request failed'), { status });
      },
    });
    await settle();
    assert.equal(fixture.state.error, 'Request failed');
    assert.equal(fixture.state.busy, false);
    assert.deepEqual(fixture.events, status === 401 ? [['signed-out']] : []);
    fixture.unmount();
  }
  for (const action of ['load', 'create', 'remove']) {
    for (const failure of [false, true]) {
      const pending = deferred();
      let calls = 0;
      let signal;
      const fixture = await mountComponent('features/plugins/PluginConfigurations.vue', {
        props: { plugin: lab },
        browser: { confirm: () => true },
        request: (_path, options) => {
          calls++;
          signal = options.signal;
          if (action !== 'load' && !options.method) {
            return { configurations: [plugin, lab] };
          }
          return pending.promise;
        },
      });
      await settle();
      let operation;
      if (action !== 'load') {
        operation = fixture.state[action]();
      }
      await fixture.state.perform(() => {
        throw new Error('busy operation ran');
      });
      assert.equal(calls, action === 'load' ? 1 : 2);
      fixture.unmount();
      assert.equal(signal.aborted, true);
      if (failure) {
        pending.reject(new Error('Late failure'));
      } else {
        pending.resolve(action === 'load' ? { configurations: [plugin] } : lab);
      }
      await operation;
      await settle();
      assert.deepEqual(fixture.events, []);
    }
  }
});

test('the plugin page switches configuration forms without sharing draft values', async () => {
  const base = {
    enabled: true,
    sha256: 'approved',
    state: 'enabled',
    manifest: {
      id: 'fixture',
      name: 'Fixture',
      version: '1',
      capabilities: [],
      secrets: [],
      configurations: true,
      views: [
        {
          id: 'main',
          title: 'Main',
          load: 'status',
          components: [
            {
              id: 'options',
              type: 'form',
              data: 'settings',
              label: 'Save and sync',
              clean_label: 'Sync',
              action: 'configure',
              after_action: 'sync',
              fields: [{ id: 'username', label: 'SSH username', type: 'text' }],
            },
          ],
        },
      ],
    },
  };
  const branch = { ...base, configuration_id: 'config-lab', configuration_name: 'Lab' };
  const requests = [];
  const fixture = await mountView('features/plugins/PluginsPage.vue', {
    request: (path) => {
      requests.push(path);
      if (path === '/plugins') {
        return { plugins: [base] };
      }
      if (path.endsWith('/configurations')) {
        return { configurations: [{ ...base, configuration_name: 'Default' }, branch] };
      }
      if (path.endsWith('/secrets')) {
        return { version: 0, secret_names: [] };
      }
      return {
        data: {
          settings: { username: path.includes('config-lab') ? 'lab-admin' : 'default-admin' },
        },
      };
    },
  });
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Open',
    ),
  );
  const field = fixture.element.querySelector('input:not([type="search"])');
  assert.equal(field.value, 'default-admin');
  await enter(field, 'unsaved-default');
  vi.stubGlobal('confirm', () => false);
  const selector = fixture.element.querySelector('#plugin-configuration');
  await enter(selector, 'config-lab', 'change');
  assert.equal(selector.value, 'fixture');
  assert.equal(field.value, 'unsaved-default');
  vi.stubGlobal('confirm', () => true);
  await enter(selector, 'config-lab', 'change');
  assert.equal(fixture.element.querySelector('input').value, 'lab-admin');
  assert.ok(requests.includes('/plugins/config-lab/secrets'));
  assert.ok(requests.includes('/plugins/config-lab/actions/status'));
  await enter(fixture.element.querySelector('input'), 'changed-lab');
  await submit(fixture.element.querySelector('form'));
  assert.ok(requests.includes('/plugins/config-lab/actions/configure'));
  assert.ok(requests.includes('/plugins/config-lab/actions/sync'));
});

test('configuration loading errors render and propagate an expired session through the page', async () => {
  const base = {
    enabled: true,
    manifest: {
      id: 'fixture',
      name: 'Fixture',
      version: '1',
      capabilities: [],
      configurations: true,
      views: [],
    },
  };
  const fixture = await mountView('features/plugins/PluginsPage.vue', {
    request: (path) => {
      if (path === '/plugins') {
        return { plugins: [base] };
      }
      throw Object.assign(new Error('Session expired'), { status: 401 });
    },
  });
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Open',
    ),
  );
  assert.match(fixture.element.textContent, /Session expired/);
  assert.equal(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Add configuration',
    ).disabled,
    true,
  );
  assert.deepEqual(fixture.events, [['signed-out']]);
});

test('server tabs use server labels, retain dirty forms and support manual keyboard activation', async () => {
  const base = { ...plugin, manifest: { ...plugin.manifest, configuration_sync: 'sync' } };
  const branch = { ...lab, manifest: base.manifest };
  const confirm = vi.fn(() => false);
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin: base },
    request: () => ({ configurations: [base, branch] }),
  });
  assert.deepEqual(fixture.events, [['select', base]]);
  fixture.events.length = 0;
  vi.stubGlobal('confirm', confirm);
  const list = fixture.element.querySelector('[role="tablist"]');
  const tabs = [...list.querySelectorAll('[role="tab"]')];
  assert.equal(fixture.element.querySelector('select'), null);
  assert.equal(list.getAttribute('aria-label'), 'Servers');
  assert.match(fixture.element.textContent, /New server/);
  assert.equal(fixture.element.textContent.includes('Configuration'), false);
  assert.deepEqual(
    tabs.map((tab) => tab.getAttribute('aria-selected')),
    ['true', 'false'],
  );
  assert.deepEqual(
    tabs.map((tab) => tab.tabIndex),
    [0, -1],
  );
  tabs[0].focus();
  for (const [key, index] of [
    ['ArrowRight', 1],
    ['ArrowRight', 0],
    ['ArrowLeft', 1],
    ['Home', 0],
    ['End', 1],
    ['x', 1],
  ]) {
    document.activeElement.dispatchEvent(
      new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }),
    );
    await settle();
    assert.equal(document.activeElement, tabs[index]);
    assert.equal(tabs[index].tabIndex, 0);
  }
  assert.deepEqual(fixture.events, [], 'arrow keys focus tabs without discarding a form');
  const stop = registerUnsavedChanges(() => true, window);
  await click(tabs[0]);
  assert.equal(
    confirm.mock.calls.length,
    0,
    'clicking the active tab must not prompt to discard its form',
  );
  await click(tabs[1]);
  assert.deepEqual(fixture.events, []);
  assert.equal(tabs[0].getAttribute('aria-selected'), 'true');
  confirm.mockReturnValue(true);
  await click(tabs[1]);
  assert.deepEqual(fixture.events, [['select', branch]]);
  await fixture.setProps({ plugin: branch });
  assert.equal(tabs[1].getAttribute('aria-selected'), 'true');
  assert.ok(fixture.element.querySelector('[aria-label="Remove server Lab"]'));
  stop();
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.getAttribute('aria-label') === 'Remove server Lab',
    ),
  );
  assert.match(confirm.mock.calls.at(-1)[0], /^Remove server "Lab"/);
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'New server',
    ),
  );
  assert.match(fixture.element.textContent, /Server name/);
  assert.equal(document.activeElement, fixture.element.querySelector('#plugin-configuration-name'));
  const newServer = [...fixture.element.querySelectorAll('button')].find(
    (button) => button.textContent.trim() === 'New server',
  );
  await enter(document.activeElement, 'Next server');
  await click(newServer);
  assert.equal(fixture.element.querySelector('#plugin-configuration-name'), null);
  await click(newServer);
  assert.equal(document.activeElement, fixture.element.querySelector('#plugin-configuration-name'));
  assert.equal(document.activeElement.value, 'Next server');
  const otherKey = new KeyboardEvent('keydown', { key: 'x', bubbles: true, cancelable: true });
  document.activeElement.dispatchEvent(otherKey);
  await settle();
  assert.ok(fixture.element.querySelector('#plugin-new-server'));
  const escape = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
  document.activeElement.dispatchEvent(escape);
  await settle();
  assert.equal(escape.defaultPrevented, true);
  assert.equal(fixture.element.querySelector('#plugin-new-server'), null);
  assert.equal(document.activeElement, newServer);
  await click(newServer);
  assert.equal(document.activeElement.value, 'Next server');
  const add = fixture.element.querySelector('#plugin-new-server button[type="submit"]');
  add.focus();
  add.dispatchEvent(
    new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
  );
  await settle();
  assert.equal(fixture.element.querySelector('#plugin-new-server'), null);
  assert.equal(document.activeElement, newServer);
});

test('a server tab X confirms removal and preserves the selected server and unsaved form', async () => {
  const base = { ...plugin, manifest: { ...plugin.manifest, configuration_sync: 'sync' } };
  const branch = { ...lab, manifest: base.manifest };
  const requests = [];
  const confirm = vi.fn(() => false);
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin: base },
    request: (path, options) => {
      requests.push({ path, method: options.method });
      return options.method ? null : { configurations: [base, branch] };
    },
  });
  fixture.events.length = 0;
  vi.stubGlobal('confirm', confirm);
  const stop = registerUnsavedChanges(() => true, window);
  const close = fixture.element.querySelector('[aria-label="Remove server Lab"]');
  assert.ok(fixture.element.querySelector('[aria-label="Remove server Default"]'));
  assert.ok(close.querySelector('svg'));
  assert.equal(
    close.closest('[role="presentation"]').querySelector('[role="tab"]').textContent.trim(),
    'Lab',
  );
  await click(close);
  assert.match(confirm.mock.calls.at(-1)[0], /Remove server "Lab"/);
  assert.equal(requests.length, 1, 'canceling confirmation must not issue DELETE');
  assert.deepEqual(fixture.events, []);
  confirm.mockReturnValue(true);
  await click(close);
  assert.deepEqual(requests.at(-1), {
    path: '/plugins/fixture/configurations/config-lab',
    method: 'DELETE',
  });
  assert.deepEqual(
    fixture.events,
    [],
    'removing a different server must not discard or reload the active form',
  );
  assert.equal(
    fixture.element.querySelector('[role="tab"][aria-selected="true"]').textContent.trim(),
    'Default',
  );
  stop();
});

test('server errors use server terminology and retain the new server name', async () => {
  const base = { ...plugin, manifest: { ...plugin.manifest, configuration_sync: 'sync' } };
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin: base },
    request: (_path, options) => {
      if (!options.method) {
        return { configurations: [base] };
      }
      throw Object.assign(new Error('configuration name must be 1-100 UTF-8 bytes'), {
        status: 400,
      });
    },
  });
  await click(
    [...fixture.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'New server',
    ),
  );
  await enter(fixture.element.querySelector('#plugin-configuration-name'), 'Lab');
  await submit(fixture.element.querySelector('form'));
  assert.match(fixture.element.textContent, /server name must be 1-100 UTF-8 bytes/);
  assert.equal(fixture.element.textContent.includes('configuration'), false);
  assert.equal(fixture.element.querySelector('#plugin-configuration-name').value, 'Lab');
});

test('Default removal confirms, clears the selected form and allows adding a server to an empty list', async () => {
  const base = { ...plugin, manifest: { ...plugin.manifest, configuration_sync: 'sync' } };
  const branch = { ...lab, manifest: base.manifest };
  const confirm = vi.fn(() => false);
  const requests = [];
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin: base },
    request: (path, options) => {
      requests.push({ path, method: options.method, body: options.body });
      if (!options.method) {
        return { configurations: [base] };
      }
      return options.method === 'POST' ? branch : null;
    },
  });
  vi.stubGlobal('confirm', confirm);
  const close = fixture.element.querySelector('[aria-label="Remove server Default"]');
  await click(close);
  assert.equal(requests.length, 1);
  assert.match(confirm.mock.calls.at(-1)[0], /Remove server "Default"/);
  assert.ok(fixture.element.querySelector('[role="tab"]'));
  confirm.mockReturnValue(true);
  await click(close);
  assert.deepEqual(requests.at(-1), {
    path: '/plugins/fixture/configurations/fixture',
    method: 'DELETE',
    body: undefined,
  });
  assert.deepEqual(fixture.events.at(-1), ['select', null]);
  assert.equal(fixture.element.querySelector('[role="tab"]'), null);
  assert.ok(fixture.element.querySelector('#plugin-new-server'));
  const newServer = [...fixture.element.querySelectorAll('button')].find(
    (button) => button.textContent.trim() === 'New server',
  );
  assert.equal(newServer.disabled, false);
  await enter(fixture.element.querySelector('#plugin-configuration-name'), 'Lab');
  await submit(fixture.element.querySelector('form'));
  assert.deepEqual(fixture.events.at(-1), ['select', branch, { created: true }]);
  assert.equal(fixture.element.querySelector('#plugin-new-server'), null);
});

test('opening a server plugin without Default selects an existing server or keeps only New server', async () => {
  for (const empty of [true, false]) {
    const base = {
      enabled: true,
      sha256: 'approved',
      state: 'enabled',
      manifest: {
        id: 'fixture',
        name: 'Fixture',
        version: '1',
        capabilities: [],
        configurations: true,
        configuration_sync: 'sync',
        views: [
          {
            id: 'main',
            title: 'Main',
            load: 'status',
            components: [{ id: 'text', type: 'text', label: 'Server settings', data: 'value' }],
          },
        ],
      },
    };
    const branch = { ...base, configuration_id: 'config-lab', configuration_name: 'Lab' };
    const requests = [];
    const fixture = await mountView('features/plugins/PluginsPage.vue', {
      request: (path) => {
        requests.push(path);
        if (path === '/plugins') {
          return { plugins: [base] };
        }
        if (path.endsWith('/configurations')) {
          return { configurations: empty ? [] : [branch] };
        }
        return { data: { value: 'Selected server' } };
      },
    });
    await click(
      [...fixture.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === 'Open',
      ),
    );
    assert.equal(
      requests.includes('/plugins/fixture/actions/status'),
      false,
      'removed Default must never be invoked',
    );
    if (empty) {
      assert.equal(fixture.element.querySelector('#plugin-server-settings'), null);
      assert.ok(fixture.element.querySelector('#plugin-new-server'));
      fixture.element
        .querySelector('#plugin-configuration-name')
        .dispatchEvent(
          new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
        );
      await settle();
      assert.equal(fixture.element.querySelector('#plugin-new-server'), null);
    } else {
      assert.ok(requests.includes('/plugins/config-lab/actions/status'));
      assert.match(fixture.element.textContent, /Selected server/);
    }
    fixture.unmount();
  }
});

test('closing the page before the new-server form renders does not focus an unmounted input', async () => {
  const base = { ...plugin, manifest: { ...plugin.manifest, configuration_sync: 'sync' } };
  const fixture = await mountView('features/plugins/PluginConfigurations.vue', {
    props: { plugin: base },
    request: () => ({ configurations: [base] }),
  });
  const focus = vi.spyOn(HTMLElement.prototype, 'focus');
  const add = [...fixture.element.querySelectorAll('button')].find(
    (button) => button.textContent.trim() === 'New server',
  );
  add.click();
  fixture.unmount();
  await settle();
  assert.equal(focus.mock.calls.length, 0);
  assert.equal(document.querySelector('#plugin-configuration-name'), null);
});

test('creating a server focuses Address after its connection loads, without focusing on later tab switches', async () => {
  const base = {
    enabled: true,
    sha256: 'approved',
    state: 'enabled',
    configuration_name: 'Default',
    manifest: {
      id: 'fixture',
      name: 'Fixture',
      version: '1',
      capabilities: [],
      configurations: true,
      configuration_sync: 'sync',
      secrets: ['address', 'token'],
      connections: [{ origin_secret: 'address', authorization_secret: 'token' }],
      views: [
        {
          id: 'main',
          title: 'Main',
          load: 'status',
          components: [{ id: 'text', type: 'text', label: 'Settings', data: 'value' }],
        },
      ],
    },
  };
  const branch = { ...base, configuration_id: 'config-lab', configuration_name: 'Lab' };
  const pending = deferred();
  let loaded = false;
  const fixture = await mountView('features/plugins/PluginsPage.vue', {
    request: (path, options) => {
      if (path === '/plugins') {
        return { plugins: [base] };
      }
      if (path.endsWith('/configurations')) {
        return options.method === 'POST' ? branch : { configurations: [base] };
      }
      if (path === '/plugins/config-lab/secrets' && !loaded) {
        return pending.promise;
      }
      if (path.endsWith('/secrets')) {
        return { version: 0, secret_names: [] };
      }
      return { data: { value: 'Server settings' } };
    },
  });
  const button = (name) =>
    [...fixture.element.querySelectorAll('button')].find(
      (item) => item.textContent.trim() === name,
    );
  await click(button('Open'));
  assert.notEqual(document.activeElement, fixture.element.querySelector('#plugin-secret-address'));
  await click(button('New server'));
  await enter(document.activeElement, 'Lab');
  await submit(fixture.element.querySelector('#plugin-new-server'));
  const address = fixture.element.querySelector('#plugin-secret-address');
  assert.ok(address.matches(':disabled'));
  assert.notEqual(document.activeElement, address);
  loaded = true;
  pending.resolve({ version: 0, secret_names: [] });
  await settle();
  assert.equal(address.matches(':disabled'), false);
  assert.equal(document.activeElement, address);
  await click(button('Default'));
  assert.notEqual(document.activeElement, fixture.element.querySelector('#plugin-secret-address'));
  await click(button('Lab'));
  assert.notEqual(document.activeElement, fixture.element.querySelector('#plugin-secret-address'));
});
