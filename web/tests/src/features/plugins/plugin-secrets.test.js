import assert from 'node:assert/strict';
import { test } from 'vitest';
import { deferred, mountComponent, settle } from '../../../support/component.js';

const plugin = { manifest: { id: 'fixture', name: 'Fixture', secrets: ['token'] } };

test('secret form loads metadata, guards requests, preserves omitted values and clears plaintext', async () => {
  const pending = deferred();
  const calls = [];
  const fixture = await mountComponent('features/plugins/PluginSecretsDialog.vue', {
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
  const fixture = await mountComponent('features/plugins/PluginSecretsDialog.vue', {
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
  const fixture = await mountComponent('features/plugins/PluginSecretsDialog.vue', {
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
  const fixture = await mountComponent('features/plugins/PluginSecretsDialog.vue', {
    props: { plugin },
    request: async () => {
      calls++;
      throw Object.assign(new Error('Sign in'), { status: 401 });
    },
  });
  await settle();
  await fixture.state.submit();
  assert.equal(calls, 1);
  assert.deepEqual(fixture.events, [['signed-out']]);
  fixture.unmount();
});
