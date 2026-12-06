import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../../../support/component.js';
import { submit } from '../../../support/dom.js';

const plugin = {
  manifest: {
    id: 'fixture',
    secrets: ['address', 'token'],
    connection_test: 'check',
    connections: [{ origin_secret: 'address', authorization_secret: 'token' }],
  },
};
const form = {
  id: 'options',
  type: 'form',
  label: 'Save and sync',
  clean_label: 'Sync',
  action: 'configure',
  after_action: 'sync',
  preview_action: 'preview',
  save_connection: true,
  fields: [{ id: 'username', label: 'Username', type: 'text' }],
};

test('preview refuses unavailable connection controls and save failures prevent configuration', async () => {
  const request = vi.fn();
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin, view: { components: [form] } },
    request,
  });
  await fixture.state.submit(form, true);
  assert.equal(fixture.state.error, 'Connection settings are not ready.');
  fixture.state.inputs['options:username'] = 'draft';
  await fixture.state.submit(form);
  assert.equal(fixture.state.error, 'Connection settings could not be saved.');
  assert.equal(request.mock.calls.length, 0);
  fixture.unmount();

  const page = await mountComponent('features/plugins/PluginsPage.vue', {
    request: () => ({ plugins: [] }),
  });
  await settle();
  assert.equal(await page.state.saveConnection(), false);
  await assert.rejects(
    page.state.previewAction('preview', {}, new AbortController().signal),
    /not ready/,
  );
  page.unmount();
});

test('sync sequences stop on failure and preserve the saved baseline after a sync failure', async () => {
  for (const stage of ['connection', 'configure', 'sync']) {
    const operations = [];
    const fixture = await mountComponent('features/plugins/PluginView.vue', {
      props: {
        plugin,
        view: { components: [form] },
        saveConnection: () => {
          operations.push('connection');
          return stage !== 'connection';
        },
      },
      request: (path) => {
        const action = path.split('/').at(-1);
        operations.push(action);
        if (action === stage) {
          throw new Error(`${stage} failed`);
        }
        return { data: {} };
      },
    });
    fixture.state.inputs['options:username'] = 'draft';
    await fixture.state.submit(form);
    assert.deepEqual(
      operations,
      stage === 'connection'
        ? ['connection']
        : stage === 'configure'
          ? ['connection', 'configure']
          : ['connection', 'configure', 'sync'],
    );
    assert.equal(fixture.state.formDirty(form), stage !== 'sync');
    assert.equal(fixture.state.busy, false);
    assert.match(fixture.state.error, stage === 'connection' ? /could not be saved/ : /failed/);
    fixture.unmount();
  }
});

test('unmount during save or configure prevents the next action', async () => {
  for (const stage of ['connection', 'configure']) {
    const pending = deferred();
    const operations = [];
    const fixture = await mountComponent('features/plugins/PluginView.vue', {
      props: {
        plugin,
        view: { components: [form] },
        saveConnection: () => {
          operations.push('connection');
          return stage === 'connection' ? pending.promise : true;
        },
      },
      request: () => {
        operations.push('configure');
        return pending.promise;
      },
    });
    fixture.state.inputs['options:username'] = 'draft';
    const saving = fixture.state.submit(form);
    await settle();
    fixture.unmount();
    pending.resolve(stage === 'connection' ? true : { data: {} });
    await saving;
    assert.deepEqual(
      operations,
      stage === 'connection' ? ['connection'] : ['connection', 'configure'],
    );
  }
});

test('combined connection form ignores Enter and previews clean values without saving or testing', async () => {
  const operations = [];
  const fixture = await mountView('features/plugins/PluginConnectionForm.vue', {
    props: { plugin, saveWithAction: true },
    request: (path, options) => {
      operations.push({ path, options });
      return !options.method
        ? { version: 4, secret_names: ['address', 'token'] }
        : { data: { hosts: [] } };
    },
  });
  assert.equal(fixture.element.querySelectorAll('button').length, 0);
  await submit(fixture.element.querySelector('form'));
  assert.equal(operations.length, 1);
  assert.equal(await fixture.instance.value.save(), true);
  const result = await fixture.instance.value.preview(
    'preview',
    { username: 'root' },
    new AbortController().signal,
  );
  assert.deepEqual(result, { data: { hosts: [] } });
  assert.equal(operations.length, 2);
  assert.equal(operations[1].path, '/plugins/fixture/actions/preview/preview');
  assert.deepEqual(operations[1].options.body, {
    version: 4,
    secrets: [],
    input: { username: 'root' },
  });
});

test('preview waits for metadata and test failures stop preview without clearing drafts', async () => {
  const initial = deferred();
  const requests = [];
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin, saveWithAction: true },
    request: (path) => {
      requests.push(path);
      if (requests.length === 1) {
        return initial.promise;
      }
      throw new Error('TLS trust rejected');
    },
  });
  await assert.rejects(
    fixture.state.previewAction('preview', {}, new AbortController().signal),
    /not ready/,
  );
  assert.equal(await fixture.state.submit(), false);
  initial.resolve({ version: 2, secret_names: ['address', 'token'] });
  await settle();
  fixture.state.rows[1].value = 'draft';
  await assert.rejects(
    fixture.state.previewAction('preview', {}, new AbortController().signal),
    /TLS trust rejected/,
  );
  assert.deepEqual(requests, ['/plugins/fixture/secrets', '/plugins/fixture/connection-test']);
  assert.equal(fixture.state.rows[1].value, 'draft');
  assert.equal(fixture.state.version, 2);
  assert.equal(fixture.state.busy, false);
  fixture.unmount();
});

test('cancelled test never starts preview or saves drafts', async () => {
  const pending = deferred();
  const requests = [];
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin, saveWithAction: true },
    request: (path, options) => {
      requests.push(path);
      return !options.method ? { version: 0, secret_names: [] } : pending.promise;
    },
  });
  await settle();
  fixture.state.rows[1].value = 'discarded';
  const preview = fixture.state.previewAction('preview', {}, new AbortController().signal);
  fixture.unmount();
  pending.resolve(null);
  await assert.rejects(preview, /cancelled/);
  assert.deepEqual(requests, ['/plugins/fixture/secrets', '/plugins/fixture/connection-test']);
});

test('connection tests complete silently on success and show only failures without saving', async () => {
  const pending = deferred();
  const requests = [];
  let fail = false;
  const fixture = await mountView('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: (path, options) => {
      requests.push(path);
      if (options.method && fail) {
        throw new Error('Connection rejected');
      }
      return !options.method ? { version: 1, secret_names: ['address', 'token'] } : pending.promise;
    },
  });
  const testButton = [...fixture.element.querySelectorAll('button')].find(
    (button) => button.textContent.trim() === 'Test connection',
  );
  testButton.click();
  await settle();
  assert.ok(testButton.querySelector('.animate-spin'));
  assert.equal(testButton.disabled, true);
  pending.resolve(null);
  await settle();
  assert.equal(fixture.element.querySelector('[role="status"]'), null);
  assert.equal(fixture.element.querySelector('[role="alert"]'), null);
  assert.equal(testButton.querySelector('.animate-spin'), null);
  assert.equal(testButton.disabled, false);
  assert.deepEqual(requests, ['/plugins/fixture/secrets', '/plugins/fixture/connection-test']);
  fail = true;
  testButton.click();
  await settle();
  assert.match(fixture.element.querySelector('[role="alert"]').textContent, /Connection rejected/);
  assert.equal(testButton.disabled, false);
  fail = false;
  testButton.click();
  await settle();
  assert.equal(fixture.element.querySelector('[role="alert"]'), null);
  assert.equal(fixture.element.querySelector('[role="status"]'), null);
  assert.equal(requests.length, 4);
});
