import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView, settle } from '../../../support/component.js';
import { submit } from '../../../support/dom.js';

test('manual archive changes offer explicit review and save unchanged settings through existing authorized actions', async () => {
  const calls = [];
  let reviewed = false;
  const confirmation = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const component = {
    id: 'options',
    type: 'form',
    label: 'Save and sync',
    clean_label: 'Sync',
    action: 'configure',
    after_action: 'sync',
    save_connection: true,
    data: 'settings',
    fields: [{ id: 'username', type: 'text', label: 'Username' }],
  };
  const fingerprint = '7'.repeat(64);
  const view = await mountView('features/plugins/PluginView.vue', {
    props: {
      plugin: {
        sha256: fingerprint,
        manifest: {
          id: 'fixture',
          name: 'Reviewed plugin',
          version: '2.0.0',
          capabilities: ['schedule:write'],
        },
      },
      view: {
        id: 'settings',
        load: 'load',
        components: [
          { id: 'status', type: 'action-status', action: 'sync', label: 'Last sync' },
          component,
        ],
      },
      saveConnection: async () => {
        calls.push('connection');
        return true;
      },
    },
    request(path, options) {
      if (path.endsWith('/reports/sync')) {
        return { state: 'never', review_required: !reviewed };
      }
      const action = path.split('/').at(-1);
      if (action === 'load') {
        return { data: { settings: { username: 'root' } } };
      }
      calls.push(action);
      if (action === 'configure') {
        assert.deepEqual(Object.entries(options.body.input), [['username', 'root']]);
        assert.equal(Object.getPrototypeOf(options.body.input), null);
        reviewed = true;
      }
      return { data: {} };
    },
  });
  const form = view.element.querySelector('form');
  assert.match(view.element.textContent, /This plugin archive changed/);
  assert.match(form.textContent, /Review and sync/);
  assert.equal(form.querySelector('input').value, 'root');
  await submit(form);
  assert.deepEqual(calls, []);
  assert.match(confirmation.mock.calls[0][0], /Reviewed plugin 2\.0\.0/);
  assert.ok(confirmation.mock.calls[0][0].includes(fingerprint));
  assert.match(confirmation.mock.calls[0][0], /schedule:write/);
  confirmation.mockReturnValue(true);
  await submit(form);
  await settle();
  assert.deepEqual(calls, ['connection', 'configure', 'sync']);
  assert.doesNotMatch(view.element.textContent, /This plugin archive changed/);
  assert.equal(form.querySelector('button[type="submit"]').textContent.trim(), 'Sync');
  assert.equal(form.querySelector('input').value, 'root');
});
