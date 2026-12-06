import assert from 'node:assert/strict';
import { test } from 'vitest';
import { deferred, mountComponent, settle } from '../../../support/component.js';

const base = { manifest: { id: 'fixture', configuration_sync: 'sync' } };
const configured = (id) => ({ ...base, configuration_id: id, connection_configured: true });

test('Sync runs all configured servers with four bounded requests and returns the selected preview', async () => {
  const gates = Array.from({ length: 6 }, deferred);
  const calls = [];
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin: configured('config-4'), view: { components: [] } },
    request: (path, options) => {
      if (!options.method) {
        assert.equal(path, '/plugins/fixture/configurations');
        return {
          configurations: [
            { ...base, connection_configured: true },
            ...Array.from({ length: 5 }, (_, index) => configured(`config-${index + 1}`)),
            { ...base, configuration_id: 'unconfigured' },
          ],
        };
      }
      assert.deepEqual(options.body, { input: {} });
      calls.push(path);
      return gates[calls.length - 1].promise;
    },
  });
  const syncing = fixture.state.invoke('sync', {});
  await settle();
  assert.equal(calls.length, 4);
  gates[0].resolve({ data: { server: 'default' } });
  await settle();
  assert.equal(calls.length, 5);
  gates[1].resolve({ data: { server: '1' } });
  await settle();
  assert.equal(calls.length, 6);
  for (let index = 2; index < 6; index++) {
    gates[index].resolve({ data: { server: String(index) } });
  }
  await syncing;
  assert.equal(fixture.state.output.server, '4');
  assert.equal(calls[0], '/plugins/fixture/actions/sync');
  assert.equal(
    calls.some((path) => path.includes('unconfigured')),
    false,
  );
  fixture.unmount();
});

test('a server failure does not stop other servers and hides private transport details', async () => {
  const calls = [];
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin: base, view: { components: [] } },
    request: (path, options) => {
      if (!options.method) {
        return {
          configurations: [
            configured('one'),
            configured('two'),
            configured('three'),
            configured('four'),
            configured('five'),
          ],
        };
      }
      calls.push(path);
      if (path.includes('/one/')) {
        throw new Error('private endpoint diagnostics');
      }
      return { data: {}, ...(path.includes('/two/') ? { error: 'private guest failure' } : {}) };
    },
  });
  await assert.rejects(fixture.state.invoke('sync', {}), /Sync failed for one or more servers/);
  assert.equal(calls.length, 5);
  assert.equal(fixture.state.error.includes('private'), false);
  fixture.unmount();
});

test('Sync requires a configured connection, handles session expiry and stops queued requests on abort', async () => {
  for (const mode of ['empty', 'expired', 'abort']) {
    const controller = new AbortController();
    const fixture = await mountComponent('features/plugins/PluginView.vue', {
      props: { plugin: base, view: { components: [] } },
      request: (_path, options) => {
        if (!options.method) {
          return { configurations: mode === 'empty' ? [] : [configured('one')] };
        }
        if (mode === 'expired') {
          throw Object.assign(new Error('Session expired'), { status: 401 });
        }
        controller.abort();
        throw new Error('Aborted');
      },
    });
    await assert.rejects(fixture.state.invoke('sync', {}, controller.signal));
    assert.deepEqual(fixture.events, mode === 'expired' ? [['signed-out']] : []);
    fixture.unmount();
  }
  const fixture = await mountComponent('features/plugins/PluginView.vue', {
    props: { plugin: base, view: { components: [] } },
    request: () => ({ configurations: [configured('one')] }),
  });
  const controller = new AbortController();
  controller.abort();
  await fixture.state.invoke('sync', {}, controller.signal);
  fixture.unmount();
});
