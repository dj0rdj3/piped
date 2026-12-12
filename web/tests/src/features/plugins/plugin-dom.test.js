import assert from 'node:assert/strict';
import proxmoxManifest from '../../../../../bundled-plugins/proxmox/package/manifest.json';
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
    secrets: [],
    views: [
      { id: 'main', title: 'Main', components: [] },
      { id: 'other', title: 'Other', components: [] },
    ],
  },
};

test('Proxmox exposes two actions and saves connection and options only with sync', async () => {
  const operations = [];
  let version = 3;
  const saved = {
    username: 'root',
    domain: 'lab.test',
    credential: 'key',
    tags: '',
    pools: '',
    automatic: false,
    interval: 15,
    notification: 'none',
  };
  const request = vi.fn((path, options) => {
    if (path === '/plugins') {
      return { plugins: [{ ...plugin, manifest: proxmoxManifest }] };
    }
    if (path === '/plugins/proxmox/configurations') {
      return {
        configurations: [
          {
            ...plugin,
            manifest: proxmoxManifest,
            configuration_name: 'Default',
            connection_configured: true,
          },
        ],
      };
    }
    if (path === '/plugins/proxmox/secrets' && !options.method) {
      return { version, secret_names: ['address', 'token-username', 'api-token'] };
    }
    if (path === '/plugins/proxmox/reports/sync') {
      return { state: 'never', notification: 'disabled' };
    }
    if (path === '/plugins/proxmox/actions/status') {
      return {
        data: {
          settings: saved,
          credentials: [{ value: 'key', label: 'SSH key' }],
          notifications: [{ value: 'none', label: 'Disabled' }],
        },
      };
    }
    operations.push({ path, body: options.body });
    if (path === '/plugins/proxmox/connection-test') {
      assert.deepEqual(options.body, {
        version: 3,
        secrets: [{ name: 'api-token', value: 'current-private-token' }],
        verify_certificates: { proxmox: true },
      });
      return null;
    }
    if (path === '/plugins/proxmox/actions/preview/preview') {
      assert.equal(options.body.input.username, 'draft-user');
      assert.deepEqual(options.body.secrets, [
        { name: 'api-token', value: 'current-private-token' },
      ]);
      return {
        data: {
          settings: { ...saved, username: 'draft-user' },
          hosts: [
            {
              name: 'app',
              address: '192.0.2.10',
              tags: 'linux',
              status: 'Will import',
              'dns-warning': 'No DNS record matching app.lab.test.',
            },
            {
              name: 'existing',
              address: 'existing.lab.test',
              status: 'Already exists - skipped',
            },
            {
              name: 'unresolved',
              address: 'No usable address',
              status: 'Skipped - no usable address',
              'address-warning':
                'No DNS record or guest IP is available. This host will be skipped during sync.',
            },
          ],
          message: '',
        },
      };
    }
    if (path === '/plugins/proxmox/secrets') {
      assert.equal(options.method, 'PUT');
      version++;
      return { version, secret_names: ['address', 'token-username', 'api-token'] };
    }
    if (path === '/plugins/proxmox/actions/configure') {
      assert.equal(options.body.input.username, 'draft-user');
      assert.equal('secrets' in options.body, false);
      return { data: { settings: { ...saved, username: 'draft-user' } } };
    }
    assert.equal(path, '/plugins/proxmox/actions/sync');
    assert.deepEqual({ ...options.body.input }, {});
    return { data: { message: '' } };
  });
  const view = await mountView('features/plugins/PluginsPage.vue', { request });
  const button = (label) =>
    [...view.element.querySelectorAll('button')].find((item) => item.textContent.trim() === label);
  await click(button('Open'));
  assert.ok(button('Preview'));
  assert.ok(button('Sync'));
  const status = view.element.querySelector('section[aria-label="Last sync"]');
  const connection = view.element.querySelector('section[aria-label="Connection settings"]');
  assert.ok(status.compareDocumentPosition(connection) & window.Node.DOCUMENT_POSITION_FOLLOWING);
  assert.equal(
    view.element.querySelector('#plugin-connection-title').textContent.trim(),
    'Connection',
  );
  assert.deepEqual(
    [...view.element.querySelectorAll('legend')].map((legend) => legend.textContent.trim()),
    ['Default host values', 'Filters', 'Sync (all servers)'],
  );
  for (const header of view.element.querySelectorAll('#plugin-connection-title, legend')) {
    assert.equal(header.classList.contains('font-mono'), false);
    assert.equal(header.classList.contains('text-xs'), false);
    assert.equal(header.classList.contains('text-muted'), false);
    for (const style of [
      'flex',
      'items-center',
      'gap-3',
      'text-sm',
      'font-[550]',
      'after:h-px',
      'after:flex-1',
      'after:bg-border',
    ]) {
      assert.ok(
        header.classList.contains(style),
        `${header.textContent.trim()} uses the section-header style`,
      );
    }
  }
  assert.equal(view.element.querySelector('section[aria-label="Status"]'), null);
  assert.equal(status.textContent.trim().replace(/\s+/g, ' '), 'Last sync: never');
  const checkbox = view.element.querySelector('#main-options-automatic');
  assert.equal(checkbox.closest('label').htmlFor, checkbox.id);
  assert.ok(checkbox.closest('label').classList.contains('items-center'));
  assert.ok(
    view.element.querySelector('#main-options-credential').classList.contains('text-foreground'),
  );
  assert.ok(connection.parentElement.classList.contains('space-y-4'));
  for (const control of view.element.querySelectorAll(
    'input[id]:not([type="checkbox"]), select[id]',
  )) {
    assert.ok(
      control.classList.contains('h-[3.125rem]'),
      'text inputs and dropdowns share one height',
    );
  }

  assert.ok(view.element.querySelector('main').classList.contains('max-w-[86rem]'));
  assert.equal(
    view.element.querySelector('[role="tabpanel"]').getAttribute('aria-labelledby'),
    'server-tab-proxmox',
  );
  assert.equal(view.element.querySelector('[role="tabpanel"]').id, 'plugin-server-settings');
  assert.equal(button('Save connection'), undefined);
  assert.equal(button('Test connection'), undefined);
  await submit(view.element.querySelector('section[aria-label="Save and sync"] form'));
  assert.deepEqual(
    operations.map(({ path }) => path),
    ['/plugins/proxmox/actions/sync'],
  );
  assert.equal(view.element.querySelector('section[aria-label="Status"]'), null);
  operations.length = 0;
  await enter(view.element.querySelector('#main-options-username'), 'draft-user');
  assert.ok(button('Save and sync'));
  assert.ok(button('Preview'));
  await enter(view.element.querySelector('#main-options-username'), 'root');
  assert.ok(button('Sync'), 'reverting option edits restores the clean action');
  await enter(view.element.querySelector('#main-options-username'), 'draft-user');
  const token = view.element.querySelector('#plugin-secret-api-token');
  await enter(token, 'current-private-token');
  assert.ok(button('Test connection and preview'));
  assert.equal(button('Preview'), undefined);
  await enter(token, '');
  assert.ok(button('Preview'), 'clearing a replacement draft restores preview only');
  assert.ok(button('Save and sync'), 'option edits remain unsaved');
  await enter(token, 'current-private-token');
  await click(button('Test connection and preview'));
  assert.deepEqual(
    operations.map(({ path }) => path),
    ['/plugins/proxmox/connection-test', '/plugins/proxmox/actions/preview/preview'],
  );
  assert.equal(token.value, 'current-private-token');
  assert.equal(view.element.querySelector('#main-options-username').value, 'draft-user');
  assert.ok(button('Save and sync'), 'preview must not mark draft options saved');
  assert.equal(
    view.element.querySelector('[role="img"]').getAttribute('title'),
    'No DNS record matching app.lab.test.',
  );
  assert.match(view.element.textContent, /192\.0\.2\.10/);
  assert.deepEqual(
    [...view.element.querySelectorAll('table th')].map((cell) => cell.textContent.trim()),
    ['Name', 'Address', 'Tags', 'Status'],
  );
  assert.deepEqual(
    [...view.element.querySelectorAll('table tbody tr')].map((row) =>
      row.querySelectorAll('td')[3].textContent.trim(),
    ),
    ['Will import', 'Already exists - skipped', 'Skipped - no usable address'],
  );
  const unavailableAddress = view.element.querySelector('td.text-error');
  assert.ok(unavailableAddress.classList.contains('font-semibold'));
  assert.equal(unavailableAddress.textContent.trim(), 'No usable address');
  assert.equal(
    unavailableAddress.querySelector('[role="img"]').getAttribute('title'),
    'No DNS record or guest IP is available. This host will be skipped during sync.',
  );
  assert.equal(unavailableAddress.querySelector('svg').getAttribute('width'), '20');
  assert.equal(view.element.querySelector('section[aria-label="Status"]'), null);

  operations.length = 0;
  await submit(view.element.querySelector('section[aria-label="Save and sync"] form'));
  assert.deepEqual(
    operations.map(({ path }) => path),
    [
      '/plugins/proxmox/secrets',
      '/plugins/proxmox/actions/configure',
      '/plugins/proxmox/actions/sync',
    ],
  );
  assert.equal(token.value, '');
  await vi.waitFor(() => assert.equal(button('Sync').disabled, false));
  assert.ok(button('Sync'));
  assert.ok(button('Preview'));
  operations.length = 0;
  await submit(view.element.querySelector('section[aria-label="Save and sync"] form'));
  assert.deepEqual(
    operations.map(({ path }) => path),
    ['/plugins/proxmox/actions/sync'],
  );
});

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
  const frame = view.element.querySelector('iframe');
  assert.equal(frame.getAttribute('sandbox'), 'allow-scripts');
  assert.equal(frame.getAttribute('referrerpolicy'), 'no-referrer');
  assert.match(
    frame.getAttribute('src'),
    /^\/api\/plugins\/fixture\/views\/main\/custom#[0-9a-f-]{36}$/,
  );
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
    request: async (path) =>
      path.endsWith('/secrets')
        ? { version: 0, secret_names: [] }
        : {
            plugins: [
              plugin,
              {
                ...plugin,
                enabled: false,
                manifest: { ...plugin.manifest, id: 'disabled', name: 'Disabled plugin' },
              },
            ],
          },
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

test('inline connection settings retain unedited values and explicitly remove retired settings', async () => {
  const request = vi
    .fn()
    .mockResolvedValueOnce({ version: 3, secret_names: ['api-token', 'old-token'] })
    .mockResolvedValueOnce({ version: 4, secret_names: ['api-token'] });
  const view = await mountView('features/plugins/PluginConnectionForm.vue', {
    props: { plugin: { ...plugin, manifest: { ...plugin.manifest, secrets: ['api-token'] } } },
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

test('plugin configuration includes write-only connection fields and a top-left back button', async () => {
  let expired = false;
  let version = 1;
  let configured = false;
  const changes = [];
  const connectionPlugin = {
    ...plugin,
    manifest: {
      ...plugin.manifest,
      secrets: ['address', 'token-username', 'api-token'],
      secret_placeholders: {
        address: 'https://pve.example.com:8006',
        'token-username': 'user@realm!token-name',
        'api-token': 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx',
      },
      connections: [
        {
          origin_secret: 'address',
          authorization_username_secret: 'token-username',
          authorization_secret: 'api-token',
        },
      ],
    },
  };
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async (path, options) => {
      if (path === '/plugins') {
        return { plugins: [connectionPlugin] };
      }
      assert.equal(path, '/plugins/fixture/secrets');
      if (options?.method) {
        if (expired) {
          throw Object.assign(new Error('Connection access expired'), { status: 401 });
        }
        changes.push(options.body);
        version++;
        configured = true;
      }
      return {
        version,
        secret_names: configured ? ['address', 'token-username', 'api-token'] : [],
      };
    },
  });
  const button = (label) =>
    [...view.element.querySelectorAll('button')].find((item) => item.textContent.trim() === label);
  assert.equal(button('Secrets'), undefined);
  await click(button('Open'));
  assert.equal(view.element.querySelector('dialog'), null);
  const back = button('Back to plugins');
  assert.ok(
    back.compareDocumentPosition(view.element.querySelector('h1')) &
      window.window.Node.DOCUMENT_POSITION_FOLLOWING,
  );
  const address = view.element.querySelector('#plugin-secret-address');
  const token = view.element.querySelector('#plugin-secret-api-token');
  assert.equal(address.type, 'url');
  assert.equal(token.type, 'password');
  assert.equal(view.element.querySelectorAll('form input:not([type=checkbox])').length, 3);
  const identity = view.element.querySelector('#plugin-secret-token-username');
  assert.equal(identity.type, 'text');
  assert.equal(address.placeholder, 'https://pve.example.com:8006');
  assert.equal(identity.placeholder, 'user@realm!token-name');
  assert.equal(token.placeholder, 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx');
  assert.equal(address.value, '');
  assert.equal(identity.value, '');
  assert.equal(token.value, '');
  assert.match(view.element.textContent, /Token username/);
  assert.equal(
    view.element.querySelector('label[for=plugin-secret-api-token]').textContent.trim(),
    'Token',
  );
  await enter(identity, 'reader@pve!inventory');
  await enter(address, 'https://pve.fixture.test:8006');
  await enter(token, 'fixture-only');
  await submit(view.element.querySelector('form'));
  assert.deepEqual(changes, [
    {
      version: 1,
      secrets: [
        { name: 'address', value: 'https://pve.fixture.test:8006' },
        { name: 'token-username', value: 'reader@pve!inventory' },
        { name: 'api-token', value: 'fixture-only' },
      ],
    },
  ]);
  assert.equal(view.element.querySelector('#plugin-secret-api-token').value, '');
  assert.equal(view.element.querySelector('#plugin-secret-address').value, '');
  assert.match(view.element.textContent, /Connection saved/);
  expired = true;
  await enter(view.element.querySelector('#plugin-secret-api-token'), 'another-fixture');
  await submit(view.element.querySelector('form'));
  assert.match(view.element.textContent, /Connection access expired/);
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
      if (path.endsWith('/secrets')) {
        return { version: 0, secret_names: [] };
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

test('plugin load actions hydrate saved options and render bounded native selection fields', async () => {
  const pending = deferred();
  const request = vi
    .fn()
    .mockReturnValueOnce(pending.promise)
    .mockResolvedValueOnce({
      data: {
        settings: { username: 'saved', key: 'two', enabled: false, ignored: {} },
        credentials: 'invalid',
      },
    });
  const form = {
    id: 'options',
    type: 'form',
    label: 'Save options',
    action: 'save',
    data: 'settings',
    fields: [
      { id: 'username', type: 'text', label: 'Username' },
      { id: 'key', type: 'select', label: 'Credential', options: 'credentials', required: true },
      { id: 'enabled', type: 'checkbox', label: 'Automatic sync' },
      { id: 'ignored', type: 'text', label: 'Ignored' },
      { id: 'interval', type: 'number', label: 'Interval' },
    ],
  };
  const view = await mountView('features/plugins/PluginView.vue', {
    props: { plugin, view: { id: 'main', load: 'status', components: [form] } },
    request,
  });
  assert.equal(request.mock.calls[0][0], '/plugins/fixture/actions/status');
  assert.equal(view.element.querySelector('select').disabled, true);
  pending.resolve({
    data: {
      settings: { username: 'deploy', key: 'one', enabled: true, ignored: {}, interval: 15 },
      credentials: [
        { value: 'one', label: '<script>Key</script>' },
        { value: 'two', label: 'Other key' },
        null,
      ],
    },
  });
  await settle();
  assert.equal(view.element.querySelector('#main-options-username').value, 'deploy');
  assert.equal(view.element.querySelector('select').value, 'one');
  assert.equal(view.element.querySelector('#main-options-interval').value, '15');
  assert.equal(view.element.querySelector('select').options.length, 4);
  assert.equal(view.element.querySelector('script'), null);
  await enter(view.element.querySelector('select'), 'two', 'change');
  await submit(view.element.querySelector('form'));
  assert.equal(request.mock.calls[1][1].body.input.key, 'two');
  assert.equal(view.element.querySelector('#main-options-username').value, 'saved');
  assert.equal(view.element.querySelector('select').options.length, 1);
});

test('plugin load failures remain visible and invalid form bindings cannot overwrite drafts', async () => {
  const request = vi
    .fn()
    .mockRejectedValueOnce(new Error('Load failed'))
    .mockResolvedValueOnce({ data: { settings: [] } });
  const view = await mountView('features/plugins/PluginView.vue', {
    props: {
      plugin,
      view: {
        id: 'main',
        load: 'status',
        components: [
          {
            id: 'form',
            type: 'form',
            action: 'save',
            label: 'Save',
            data: 'settings',
            fields: [{ id: 'name', type: 'text', label: 'Name' }],
          },
        ],
      },
    },
    request,
  });
  assert.match(view.element.textContent, /Load failed/);
  await enter(view.element.querySelector('input'), 'Retain draft');
  await submit(view.element.querySelector('form'));
  assert.equal(view.element.querySelector('input').value, 'Retain draft');
});

test('plugin action updates preserve unrelated saved choices and form drafts', async () => {
  const request = vi
    .fn()
    .mockResolvedValueOnce({
      data: {
        settings: { key: 'one' },
        credentials: [{ value: 'one', label: 'Deploy key' }],
      },
    })
    .mockResolvedValueOnce({ data: { message: 'Synced' } });
  const view = await mountView('features/plugins/PluginView.vue', {
    props: {
      plugin,
      view: {
        id: 'main',
        load: 'status',
        components: [
          {
            id: 'options',
            type: 'form',
            label: 'Save',
            action: 'save',
            data: 'settings',
            fields: [{ id: 'key', type: 'select', label: 'Credential', options: 'credentials' }],
          },
          { id: 'sync', type: 'button', label: 'Sync', action: 'sync' },
        ],
      },
    },
    request,
  });
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Sync',
    ),
  );
  assert.equal(view.element.querySelector('select').options.length, 2);
  assert.equal(view.element.querySelector('select').value, 'one');
});

test('connection drafts never enter WASI action input and guard navigation', async () => {
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const inputs = [];
  const configuredPlugin = {
    ...plugin,
    manifest: {
      ...plugin.manifest,
      secrets: ['api-token'],
      views: [
        {
          id: 'main',
          title: 'Main',
          components: [
            {
              id: 'options',
              type: 'form',
              label: 'Save options',
              action: 'configure',
              fields: [{ id: 'username', type: 'text', label: 'SSH username' }],
            },
          ],
        },
      ],
    },
  };
  const view = await mountView('features/plugins/PluginsPage.vue', {
    request: async (path, options) => {
      if (path === '/plugins') {
        return { plugins: [configuredPlugin] };
      }
      if (path.endsWith('/secrets')) {
        return { version: 1, secret_names: ['api-token'] };
      }
      assert.equal(path, '/plugins/fixture/actions/configure');
      inputs.push(options.body.input);
      return { data: {} };
    },
  });
  const button = (label) =>
    [...view.element.querySelectorAll('button')].find((item) => item.textContent.trim() === label);
  await click(button('Open'));
  await enter(view.element.querySelector('#plugin-secret-api-token'), 'private-connection-draft');
  const username = view.element.querySelector('#main-options-username');
  await enter(username, 'deploy');
  await submit(username.closest('form'));
  assert.deepEqual(
    inputs.map((input) => ({ ...input })),
    [{ username: 'deploy' }],
  );
  assert.ok(!JSON.stringify(inputs).includes('private-connection-draft'));
  await click(button('Back to plugins'));
  assert.equal(confirm.mock.calls.length, 1);
  assert.equal(
    view.element.querySelector('#plugin-secret-api-token').value,
    'private-connection-draft',
  );
  confirm.mockReturnValue(true);
  await click(button('Back to plugins'));
  assert.equal(view.element.querySelector('#plugin-secret-api-token'), null);
  assert.equal(view.element.querySelector('h1').textContent, 'Plugins');
});
