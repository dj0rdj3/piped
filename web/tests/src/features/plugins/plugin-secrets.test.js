import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../../../support/component.js';

const plugin = { manifest: { id: 'fixture', name: 'Fixture', secrets: ['token'] } };

const connectionPlugin = {
  manifest: {
    id: 'fixture',
    secrets: ['address', 'token', 'other'],
    connection_test: 'check',
    connections: [{ origin_secret: 'address', authorization_secret: 'token' }],
  },
};

test('connection tests preserve drafts, filter unrelated secrets and honor removals', async () => {
  const initial = deferred();
  const pending = deferred();
  const requests = [];
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin: connectionPlugin },
    request: (path, options) => {
      requests.push({ path, options });
      return requests.length === 1
        ? initial.promise
        : requests.length === 2
          ? pending.promise
          : null;
    },
  });
  await fixture.state.testConnection();
  assert.equal(requests.length, 1);
  initial.resolve({ version: 7, secret_names: ['address', 'token', 'retired'] });
  await settle();
  fixture.state.rows[1].value = 'current-token';
  fixture.state.rows[2].value = 'unrelated-draft';
  fixture.state.rows[3].remove = true;
  const testing = fixture.state.testConnection();
  await fixture.state.testConnection();
  await fixture.state.submit();
  fixture.state.reload();
  assert.equal(requests.length, 2);
  assert.deepEqual(requests[1].options.body, {
    version: 7,
    secrets: [{ name: 'token', value: 'current-token' }],
  });
  assert.equal(fixture.state.testing, true);
  pending.resolve(null);
  await testing;
  assert.equal(fixture.state.version, 7);
  assert.equal(fixture.state.rows[1].value, 'current-token');
  assert.equal(fixture.state.dirty, true);
  assert.equal(fixture.state.busy, false);
  assert.equal(fixture.state.testing, false);
  assert.equal(fixture.state.error, '');
  fixture.state.rows[1].remove = true;
  await settle();
  await fixture.state.testConnection();
  assert.deepEqual(requests[2].options.body, {
    version: 7,
    secrets: [{ name: 'token', remove: true }],
  });
  assert.equal(fixture.state.rows[1].remove, true);
  assert.deepEqual(fixture.events, []);
  assert.equal(
    requests.some(({ options }) => options.method === 'PUT'),
    false,
  );
  fixture.unmount();
});

test('unchanged connection tests send only the saved version and retain drafts after errors', async () => {
  for (const status of [400, 401]) {
    let body;
    const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
      props: { plugin: connectionPlugin },
      request: (_path, options) => {
        if (!options.method) {
          return { version: 2, secret_names: ['address', 'token'] };
        }
        body = options.body;
        throw Object.assign(new Error('Connection rejected'), { status });
      },
    });
    await settle();
    await fixture.state.testConnection();
    assert.deepEqual(body, { version: 2, secrets: [] });
    assert.equal(fixture.state.busy, false);
    assert.equal(fixture.state.testing, false);
    assert.equal(fixture.state.dirty, false);
    assert.equal(fixture.state.error, 'Connection rejected');
    assert.deepEqual(fixture.events, status === 401 ? [['signed-out']] : []);
    fixture.unmount();
  }
});

test('connection tests abort on unmount and ignore late success or failure', async () => {
  for (const failure of [false, true]) {
    const pending = deferred();
    let signal;
    const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
      props: { plugin: connectionPlugin },
      request: (_path, options) => {
        if (!options.method) {
          return { version: 0, secret_names: [] };
        }
        signal = options.signal;
        return pending.promise;
      },
    });
    await settle();
    fixture.state.rows[1].value = 'discard-on-unmount';
    const testing = fixture.state.testConnection();
    fixture.unmount();
    assert.equal(signal.aborted, true);
    assert.equal(fixture.state.rows[1].value, '');
    if (failure) {
      pending.reject(Object.assign(new Error('Late error'), { status: 401 }));
    } else {
      pending.resolve(null);
    }
    await testing;
    assert.deepEqual(fixture.events, []);
    assert.equal(fixture.state.error, '');
  }
});

test('secret form loads metadata, guards requests, preserves omitted values and clears plaintext', async () => {
  const pending = deferred();
  const calls = [];
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: async (path, options) => {
      calls.push({ path, options });
      if (calls.length === 1) {
        return { version: 3, secret_names: ['token'] };
      }
      return pending.promise;
    },
  });
  await settle();
  assert.equal(fixture.state.rows[0].configured, true);
  assert.equal(fixture.state.dirty, false);
  fixture.state.rows[0].value = 'private-draft';
  assert.equal(fixture.state.dirty, true);
  const saving = fixture.state.submit();
  await fixture.state.submit();
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[1].options.body, {
    version: 3,
    secrets: [{ name: 'token', value: 'private-draft' }],
  });
  pending.resolve({ version: 4, secret_names: ['token'] });
  await saving;
  assert.equal(fixture.state.rows[0].value, '');
  assert.deepEqual(fixture.events, [['saved']]);
  fixture.unmount();
});

test('secret form supports explicit removal and clears failed drafts', async () => {
  let body;
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: async (_path, options) => {
      if (!options.method) {
        return { version: 2, secret_names: ['token', 'retired'] };
      }
      body = options.body;
      throw Object.assign(new Error('Refresh and try again'), { status: 409 });
    },
  });
  await settle();
  assert.equal(fixture.state.rows[1].retired, true);
  assert.equal(fixture.state.dirty, false);
  fixture.state.rows[0].value = 'discard-this';
  fixture.state.rows[0].remove = true;
  fixture.state.rows[1].remove = true;
  await fixture.state.submit();
  assert.deepEqual(body.secrets, [
    { name: 'token', remove: true },
    { name: 'retired', remove: true },
  ]);
  assert.equal(fixture.state.rows[0].value, '');
  assert.match(fixture.state.error, /Refresh/);
  fixture.unmount();
});

test('secret form cancels loads and ignores late responses after unmount', async () => {
  const pending = deferred();
  let signal;
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: (_path, options) => {
      signal = options.signal;
      return pending.promise;
    },
  });
  fixture.state.rows[0].value = 'draft';
  fixture.unmount();
  assert.equal(signal.aborted, true);
  assert.equal(fixture.state.rows[0].value, '');
  pending.resolve({ version: 9, secret_names: ['token'] });
  await settle();
  assert.equal(fixture.state.version, 0);
  assert.deepEqual(fixture.events, []);
});

test('secret form cannot save when metadata failed to load', async () => {
  let calls = 0;
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: async () => {
      calls++;
      throw Object.assign(new Error('Sign in'), { status: 401 });
    },
  });
  await settle();
  await fixture.state.submit();
  assert.equal(calls, 1);
  await fixture.state.testConnection();
  assert.equal(calls, 1);
  assert.deepEqual(fixture.events, [['signed-out']]);
  fixture.unmount();
});

test('inline connection saves update versions and configured state without reading stored values', async () => {
  const writes = [];
  let current = 3;
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    request: async (_path, options) => {
      if (!options.method) {
        return {
          version: current,
          secret_names: ['token'],
          values: { token: 'must-not-populate' },
        };
      }
      writes.push(options.body);
      current++;
      return { version: current, secret_names: options.body.secrets[0].remove ? [] : ['token'] };
    },
  });
  await fixture.state.submit();
  assert.equal(writes.length, 0);
  assert.equal(fixture.state.rows[0].value, '');
  fixture.state.rows[0].value = 'replacement';
  await fixture.state.submit();
  assert.equal(fixture.state.version, 4);
  assert.equal(fixture.state.rows[0].configured, true);
  assert.equal(fixture.state.dirty, false);
  fixture.state.rows[0].remove = true;
  await fixture.state.submit();
  assert.deepEqual(writes, [
    { version: 3, secrets: [{ name: 'token', value: 'replacement' }] },
    { version: 4, secrets: [{ name: 'token', remove: true }] },
  ]);
  assert.equal(fixture.state.rows[0].configured, false);
  assert.equal(fixture.state.rows[0].remove, false);
  assert.equal(fixture.state.version, 5);
  fixture.unmount();
});

test('connection reload respects pending work and unsaved drafts, then refreshes metadata', async () => {
  const initial = deferred();
  const save = deferred();
  const reload = deferred();
  let calls = 0;
  const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValueOnce(true);
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin },
    browser: { confirm },
    request: () => {
      calls++;
      return calls === 1 ? initial.promise : calls === 2 ? save.promise : reload.promise;
    },
  });
  fixture.state.reload();
  assert.equal(calls, 1);
  initial.resolve({ version: 0, secret_names: [] });
  await settle();
  fixture.state.rows[0].value = 'draft';
  const saving = fixture.state.submit();
  fixture.state.reload();
  assert.equal(calls, 2);
  save.resolve({ version: 1, secret_names: ['token'] });
  await saving;
  fixture.state.rows[0].value = 'unsaved';
  fixture.state.reload();
  assert.equal(calls, 2);
  assert.equal(fixture.state.rows[0].value, 'unsaved');
  fixture.state.reload();
  assert.equal(calls, 3);
  assert.equal(fixture.state.rows[0].value, '');
  assert.equal(fixture.state.ready, false);
  reload.resolve({ version: 2, secret_names: ['token'] });
  await settle();
  assert.equal(fixture.state.version, 2);
  assert.equal(fixture.state.ready, true);
  assert.equal(confirm.mock.calls.length, 2);
  fixture.state.reload();
  await settle();
  assert.equal(calls, 4);
  assert.equal(confirm.mock.calls.length, 2);
  fixture.unmount();
});

test('connection load and save ignore late errors or successes after unmount', async () => {
  for (const operation of ['load', 'save']) {
    for (const failure of [false, true]) {
      const pending = deferred();
      let writes = 0;
      const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
        props: { plugin },
        request: (_path, options) => {
          if (options.method) {
            writes++;
          }
          return operation === 'save' && !options.method
            ? Promise.resolve({ version: 1, secret_names: [] })
            : pending.promise;
        },
      });
      let saving;
      if (operation === 'save') {
        await settle();
        fixture.state.rows[0].value = 'discard-on-leave';
        saving = fixture.state.submit();
        assert.equal(writes, 1);
      }
      fixture.unmount();
      if (failure) {
        pending.reject(Object.assign(new Error('Late private error'), { status: 401 }));
      } else {
        pending.resolve({ version: 2, secret_names: ['token'] });
      }
      if (saving) {
        await saving;
      }
      await settle();
      assert.deepEqual(fixture.events, []);
      assert.equal(fixture.state.error, '');
      assert.equal(fixture.state.rows[0].value, '');
    }
  }
});

test('empty declarations still allow removal of retained settings', async () => {
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: { plugin: { manifest: { id: 'fixture' } } },
    request: async (_path, options) =>
      options.method ? { version: 2, secret_names: [] } : { version: 1, secret_names: ['retired'] },
  });
  await settle();
  assert.equal(fixture.state.rows[0].retired, true);
  fixture.state.rows[0].remove = true;
  await fixture.state.submit();
  assert.equal(fixture.state.rows.length, 0);
  fixture.unmount();
});

test('connection hints use only declared own metadata and never populate values', async () => {
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: {
      plugin: {
        manifest: {
          id: 'fixture',
          secrets: ['constructor', 'token'],
          secret_placeholders: { token: 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx' },
        },
      },
    },
    request: async () => ({ version: 1, secret_names: ['constructor'] }),
  });
  await settle();
  assert.equal(fixture.state.placeholder(fixture.state.rows[0]), 'Leave empty to keep');
  assert.equal(
    fixture.state.placeholder(fixture.state.rows[1]),
    'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx',
  );
  assert.equal(fixture.state.rows[1].value, '');
  fixture.unmount();
});

test('connection autofocus ignores failed loads and late responses after unmount', async () => {
  for (const removed of [false, true]) {
    const pending = deferred();
    const fixture = await mountView('features/plugins/PluginConnectionForm.vue', {
      props: { plugin: connectionPlugin, autofocus: true },
      request: () => pending.promise,
    });
    const focus = vi.spyOn(HTMLElement.prototype, 'focus');
    if (removed) {
      fixture.unmount();
      pending.resolve({ version: 0, secret_names: [] });
    } else {
      pending.reject(new Error('Connection metadata unavailable'));
    }
    await settle();
    assert.equal(focus.mock.calls.length, 0);
    fixture.unmount();
    focus.mockRestore();
  }
});

test('connection autofocus runs only once even when metadata is reloaded', async () => {
  let requests = 0;
  const fixture = await mountView('features/plugins/PluginConnectionForm.vue', {
    props: { plugin: connectionPlugin, autofocus: true },
    request: () => {
      requests++;
      return { version: 0, secret_names: [] };
    },
  });
  const address = fixture.element.querySelector('#plugin-secret-address');
  assert.equal(document.activeElement, address);
  const reload = fixture.element.querySelector('[aria-label="Reload connection settings"]');
  reload.focus();
  reload.click();
  await settle();
  assert.equal(requests, 2);
  assert.notEqual(document.activeElement, address);
});

test('certificate verification defaults on and a scoped exception follows drafts, previews and saves', async () => {
  const requests = [];
  const fixture = await mountComponent('features/plugins/PluginConnectionForm.vue', {
    props: {
      plugin: {
        manifest: {
          ...connectionPlugin.manifest,
          connections: [
            {
              id: 'proxmox',
              origin_secret: 'address',
              authorization_secret: 'token',
              insecure_skip_verify: true,
            },
          ],
        },
      },
    },
    request: (path, options) => {
      requests.push({ path, body: options.body });
      if (!options.method) {
        return { version: 7, secret_names: ['address', 'token'] };
      }
      if (options.method === 'PUT') {
        return {
          version: 8,
          secret_names: ['address', 'token'],
          verify_certificates: { proxmox: false },
        };
      }
      return { data: {} };
    },
  });
  await settle();
  assert.equal(fixture.state.certificates[0].verify, true);
  assert.equal(fixture.state.dirty, false);
  fixture.state.certificates[0].verify = false;
  assert.equal(fixture.state.dirty, true);
  await fixture.state.testConnection();
  assert.deepEqual(requests.at(-1).body, {
    version: 7,
    secrets: [],
    verify_certificates: { proxmox: false },
  });
  assert.equal(fixture.state.version, 7);
  assert.equal(fixture.state.dirty, true);
  await fixture.state.previewAction('preview', {}, new AbortController().signal);
  assert.deepEqual(requests.at(-1).body, {
    version: 7,
    secrets: [],
    verify_certificates: { proxmox: false },
    input: {},
  });
  assert.equal(await fixture.state.submit(), true);
  assert.equal(fixture.state.version, 8);
  assert.equal(fixture.state.certificates[0].verify, false);
  assert.equal(fixture.state.dirty, false);
  fixture.state.certificates[0].verify = true;
  assert.equal(fixture.state.dirty, true);
  fixture.unmount();
});

test('multiple connection certificate controls identify and preserve their own policies', async () => {
  let saved;
  const fixture = await mountView('features/plugins/PluginConnectionForm.vue', {
    props: {
      plugin: {
        manifest: {
          ...connectionPlugin.manifest,
          id: 'multiple',
          secrets: ['address', 'token'],
          connections: [
            {
              id: 'primary',
              origin_secret: 'address',
              authorization_secret: 'token',
              insecure_skip_verify: true,
            },
            {
              id: 'secondary',
              origin_secret: 'address',
              authorization_secret: 'token',
              insecure_skip_verify: true,
            },
          ],
        },
      },
    },
    request: (_path, options) => {
      if (!options.method) {
        return {
          version: 2,
          secret_names: [],
          verify_certificates: { primary: true, secondary: false },
        };
      }
      saved = options.body;
      return { version: 3, secret_names: [], verify_certificates: saved.verify_certificates };
    },
  });
  assert.match(fixture.element.textContent, /Verify server certificate.*primary/);
  assert.match(fixture.element.textContent, /Verify server certificate.*secondary/);
  const checkboxes = fixture.element.querySelectorAll('input[type="checkbox"]');
  assert.equal(checkboxes.length, 2);
  assert.equal(checkboxes[0].checked, true);
  assert.equal(checkboxes[1].checked, false);
  checkboxes[1].checked = true;
  checkboxes[1].dispatchEvent(new Event('change', { bubbles: true }));
  await settle();
  fixture.element
    .querySelector('form')
    .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await settle();
  assert.deepEqual(saved, {
    version: 2,
    secrets: [],
    verify_certificates: { primary: true, secondary: true },
  });
  fixture.unmount();
});
