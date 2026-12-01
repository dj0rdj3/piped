import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../../../support/component.js';
import { click, enter, submit } from '../../../support/dom.js';

const plugin = {
  enabled: true,
  state: 'enabled',
  sha256: 'fixture',
  manifest: {
    id: 'fixture',
    name: 'Fixture plugin',
    version: '1.0.0',
    capabilities: [],
    secrets: ['api-token'],
    views: [
      { id: 'main', title: 'Main', components: [] },
      { id: 'other', title: 'Other', components: [] },
    ],
  },
};

test('plugin controls convert field types and render escaped scalar and tabular output', async () => {
  const pending = deferred();
  const request = vi
    .fn()
    .mockReturnValueOnce(pending.promise)
    .mockResolvedValueOnce({ error: 'Action rejected.' })
    .mockRejectedValueOnce(Object.assign(new Error('Expired'), { status: 401 }));
  const view = await mountView('features/plugins/PluginView.vue', {
    props: {
      plugin,
      view: {
        id: 'main',
        components: [
          { id: 'static', type: 'text', label: 'Static', text: 'Static fixture' },
          { id: 'result', type: 'text', label: 'Result', data: 'result' },
          {
            id: 'table',
            type: 'table',
            label: 'Rows',
            data: 'rows',
            columns: [
              { key: 'name', label: 'Name' },
              { key: 'value', label: 'Value' },
            ],
          },
          {
            id: 'form',
            type: 'form',
            label: 'Submit fixture',
            action: 'echo',
            fields: [
              { id: 'name', type: 'text', label: 'Name', required: true },
              { id: 'count', type: 'number', label: 'Count' },
              { id: 'enabled', type: 'checkbox', label: 'Enabled' },
            ],
          },
          { id: 'refresh', type: 'button', label: 'Refresh fixture', action: 'echo' },
          { id: 'custom', type: 'custom', label: 'Custom fixture', height: 200 },
        ],
      },
    },
    request,
  });
  assert.match(view.element.textContent, /No results/);
  assert.match(view.element.textContent, /cannot enforce plugin network isolation/);
  assert.equal(view.element.querySelector('iframe'), null);
  await enter(view.element.querySelector('#main-form-name'), '<script>fixture</script>');
  await enter(view.element.querySelector('#main-form-count'), '42');
  await click(view.element.querySelector('#main-form-enabled'));
  await submit(view.element.querySelector('form'));
  assert.equal(view.element.querySelector('#main-form-name').disabled, true);
  assert.deepEqual(
    { ...request.mock.calls[0][1].body.input },
    { name: '<script>fixture</script>', count: 42, enabled: true },
  );
  pending.resolve({
    data: {
      result: '<img src=x onerror=alert(1)>',
      rows: [
        { name: '<script>fixture</script>', value: true },
        { name: 7, value: { secret: 'not a scalar' } },
      ],
    },
  });
  await settle();
  assert.equal(view.element.querySelector('img,script'), null);
  assert.match(view.element.textContent, /<img src=x onerror=alert\(1\)>/);
  assert.match(view.element.querySelector('tbody').textContent, /true/);
  assert.doesNotMatch(view.element.textContent, /not a scalar/);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Refresh fixture',
    ),
  );
  assert.match(view.element.textContent, /Action rejected/);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Refresh fixture',
    ),
  );
  assert.deepEqual(view.events, [['signed-out']]);
});

test('plugin catalog filters entries and switches views without losing navigation', async () => {
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async () => ({
      plugins: [
        plugin,
        {
          ...plugin,
          enabled: false,
          manifest: { ...plugin.manifest, id: 'disabled', name: 'Disabled plugin' },
        },
      ],
    }),
  });
  const rows = view.element.querySelectorAll('tbody tr');
  assert.equal(rows[1].querySelector('button').disabled, true);
  await enter(view.element.querySelector('#search-plugins'), 'absent');
  assert.match(view.element.textContent, /No matching plugins/);
  await enter(view.element.querySelector('#search-plugins'), 'Fixture');
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Open',
    ),
  );
  assert.equal(view.element.querySelector('h1').textContent, 'Fixture plugin');
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Other',
    ),
  );
  assert.equal(view.element.querySelector('[aria-pressed="true"]').textContent.trim(), 'Other');
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Back to plugins',
    ),
  );
  assert.equal(view.element.querySelector('h1').textContent, 'Plugins');
});

test('plugin secrets retain unedited values and explicitly remove retired secrets', async () => {
  const request = vi
    .fn()
    .mockResolvedValueOnce({ version: 3, secret_names: ['api-token', 'old-token'] })
    .mockResolvedValueOnce({});
  const view = await mountView('features/plugins/PluginSecretsDialog.vue', {
    props: { plugin },
    request,
  });
  assert.equal(
    view.element.querySelector('#plugin-secret-api-token').placeholder,
    'Leave empty to keep',
  );
  assert.equal(view.element.querySelector('#plugin-secret-old-token'), null);
  await enter(view.element.querySelector('#plugin-secret-api-token'), 'fixture-replacement');
  await click(view.element.querySelectorAll('input[type="checkbox"]')[1]);
  await submit(view.element.querySelector('form'));
  assert.deepEqual(request.mock.calls[1][1].body, {
    version: 3,
    secrets: [
      { name: 'api-token', value: 'fixture-replacement' },
      { name: 'old-token', remove: true },
    ],
  });
  assert.equal(view.element.querySelector('#plugin-secret-api-token').value, '');
  assert.deepEqual(view.events, [['saved']]);
});

test('plugin catalog secret dialogs close, save and forward expired sessions', async () => {
  let expired = false;
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async (path, options) => {
      if (path === '/plugins') {
        return { plugins: [plugin] };
      }
      if (options?.method && expired) {
        throw Object.assign(new Error('Secret access expired'), { status: 401 });
      }
      return { version: 1, secret_names: [] };
    },
  });
  const open = async () =>
    click(
      [...view.element.querySelectorAll('button')].find(
        (button) => button.textContent.trim() === 'Secrets',
      ),
    );
  await open();
  await click(
    [...view.element.querySelectorAll('dialog button')].find(
      (button) => button.textContent.trim() === 'Cancel',
    ),
  );
  assert.equal(view.element.querySelector('dialog'), null);
  await open();
  await click(view.element.querySelector('[aria-label="Close dialog"]'));
  assert.equal(view.element.querySelector('dialog'), null);
  await open();
  await enter(view.element.querySelector('#plugin-secret-api-token'), 'fixture-only');
  await submit(view.element.querySelector('form'));
  assert.equal(view.element.querySelector('dialog'), null);
  expired = true;
  await open();
  await submit(view.element.querySelector('form'));
  assert.match(view.element.textContent, /Secret access expired/);
  assert.deepEqual(view.events, [['signed-out']]);
});

test('plugin catalog errors are visible and expired reads revoke the current session', async () => {
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async () => {
      throw Object.assign(new Error('Catalog expired'), { status: 401 });
    },
  });
  assert.match(view.element.textContent, /Catalog expired/);
  assert.deepEqual(view.events, [['signed-out']]);
});

test('plugin drafts survive cancelled view changes and action expiry reaches the catalog owner', async () => {
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const editable = {
    ...plugin,
    manifest: {
      ...plugin.manifest,
      views: [
        {
          id: 'main',
          title: 'Main',
          components: [
            {
              id: 'form',
              type: 'form',
              label: 'Save draft',
              action: 'echo',
              fields: [{ id: 'name', type: 'text', label: 'Name', required: true }],
            },
          ],
        },
        plugin.manifest.views[1],
      ],
    },
  };
  const writes = [];
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async (path, options) => {
      if (path === '/plugins' && !options.method) {
        return { plugins: [editable] };
      }
      assert.equal(path, '/plugins/fixture/actions/echo');
      assert.equal(options.method, 'POST');
      writes.push(options.body);
      throw Object.assign(new Error('Session expired'), { status: 401 });
    },
  });
  const button = (label) =>
    [...view.element.querySelectorAll('button')].find((item) => item.textContent.trim() === label);
  await click(button('Open'));
  await enter(view.element.querySelector('#main-form-name'), 'Unsaved draft');
  await click(button('Back to plugins'));
  await click(button('Other'));
  assert.equal(confirm.mock.calls.length, 2);
  assert.equal(view.element.querySelector('#main-form-name').value, 'Unsaved draft');
  assert.equal(view.element.querySelector('[aria-pressed="true"]').textContent.trim(), 'Main');
  assert.equal(writes.length, 0);
  await submit(view.element.querySelector('form'));
  assert.equal(writes.length, 1);
  assert.deepEqual({ ...writes[0].input }, { name: 'Unsaved draft' });
  assert.match(view.element.textContent, /Session expired/);
  assert.deepEqual(view.events, [['signed-out']]);
});

test('concurrent plugin invocations cannot bypass the execution lock', async (t) => {
  const pending = deferred();
  const request = vi.fn(() => pending.promise);
  const view = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin, view: plugin.manifest.views[0] },
    request,
  });
  t.onTestFinished(view.unmount);
  const first = view.state.invoke('echo', {});
  await assert.rejects(view.state.invoke('echo', {}), /execution is busy/);
  assert.equal(request.mock.calls.length, 1);
  pending.resolve({ data: {} });
  await first;
});
