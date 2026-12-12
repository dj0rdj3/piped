import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';
import { click } from '../../../support/dom.js';

const report = {
  state: 'failed',
  started_at: new Date(2024, 0, 2, 3, 4).getTime() / 1000,
  finished_at: new Date(2024, 0, 2, 3, 8).getTime() / 1000,
  notification: 'sent',
};

test('plugin status polls independently, renders timestamps, refreshes and reports authorization failures', async () => {
  let poll;
  const clear = vi.spyOn(window, 'clearInterval');
  vi.spyOn(window, 'setInterval').mockImplementation((callback, interval) => {
    assert.equal(interval, 10000);
    poll = callback;
    return 42;
  });
  const pending = deferred();
  const request = vi
    .fn()
    .mockReturnValueOnce(pending.promise)
    .mockResolvedValueOnce(report)
    .mockRejectedValueOnce(new Error('Unavailable'))
    .mockRejectedValueOnce(Object.assign(new Error('Expired'), { status: 401 }))
    .mockResolvedValueOnce({
      state: 'never',
      started_at: 0,
      finished_at: 0,
      notification: 'disabled',
    });
  const view = await mountView('features/plugins/PluginActionStatus.vue', {
    props: { pluginId: 'fixture', action: 'sync', refresh: 0 },
    request,
  });
  assert.match(view.element.textContent, /Loading status/);
  poll();
  assert.equal(request.mock.calls.length, 1);
  pending.resolve(report);
  await settle();
  assert.equal(
    view.element.querySelector('dl > div').textContent.trim().replace(/\s+/g, ' '),
    'Last sync: 02 Jan 2024, 03:08 (failed)',
  );
  assert.doesNotMatch(view.element.textContent, /Outcome:|Started:|Finished:/);
  assert.equal(view.element.querySelectorAll('dl > div').length, 1);
  assert.doesNotMatch(view.element.textContent, /Failure notification|sent/);
  assert.equal(request.mock.calls[0][0], '/plugins/fixture/reports/sync');
  await view.setProps({ refresh: 1 });
  poll();
  await settle();
  assert.match(view.element.textContent, /Unavailable/);
  poll();
  await settle();
  assert.deepEqual(
    view.events.filter(([name]) => name === 'signed-out'),
    [['signed-out']],
  );
  assert.deepEqual(
    view.events.filter(([name]) => name === 'review-required'),
    [
      ['review-required', false],
      ['review-required', false],
    ],
  );
  poll();
  await settle();
  assert.equal(
    view.element.querySelector('dl').textContent.trim().replace(/\s+/g, ' '),
    'Last sync: never',
  );
  assert.doesNotMatch(view.element.textContent, /Started:|Expired/);
  view.unmount();
  assert.ok(request.mock.calls[0][1].signal.aborted);
  assert.ok(clear.mock.calls.some(([id]) => id === 42));
  poll();
  assert.equal(request.mock.calls.length, 5);
});

test('plugin status ignores late responses and errors after unmount', async () => {
  for (const rejected of [false, true]) {
    const pending = deferred();
    const view = await mountView('features/plugins/PluginActionStatus.vue', {
      props: { pluginId: 'fixture', action: 'sync', refresh: 0 },
      request: () => pending.promise,
    });
    view.unmount();
    if (rejected) {
      pending.reject(new Error('Late error'));
    } else {
      pending.resolve(report);
    }
    await settle();
    assert.deepEqual(view.events, []);
  }
});

test('native plugin status refreshes after failed actions and forwards sign-out', async () => {
  let statusCalls = 0;
  const view = await mountView('features/plugins/PluginView.vue', {
    props: {
      plugin: { manifest: { id: 'fixture' } },
      view: {
        id: 'main',
        components: [
          { id: 'status', type: 'action-status', label: 'Last sync', action: 'sync' },
          { id: 'sync', type: 'button', label: 'Sync now', action: 'sync' },
        ],
      },
    },
    request: async (path) => {
      if (path.includes('/reports/')) {
        statusCalls++;
        if (statusCalls > 1) {
          throw Object.assign(new Error('Expired'), { status: 401 });
        }
        return report;
      }
      assert.equal(path, '/plugins/fixture/actions/sync');
      return { error: 'Sync failed.' };
    },
  });
  click(view.element.querySelector('button'));
  await settle();
  assert.equal(statusCalls, 2);
  assert.deepEqual(view.events, [['signed-out']]);
  assert.equal(view.element.querySelector('section[aria-label="Last sync"] h3'), null);
  assert.match(view.element.textContent, /Last sync:/);
});

test('action status uses its manifest label for the inline summary', async () => {
  const view = await mountView('features/plugins/PluginActionStatus.vue', {
    props: { pluginId: 'fixture', action: 'refresh', refresh: 0, label: 'Last inventory refresh' },
    request: () => ({ state: 'never' }),
  });
  assert.equal(view.element.querySelector('dt').textContent, 'Last inventory refresh:');
  assert.doesNotMatch(view.element.textContent, /Last sync|Outcome/);
});

test('sync summaries show completion time or the unfinished attempt start time inline', async () => {
  const started = new Date(2024, 0, 2, 3, 4).getTime() / 1000;
  const finished = new Date(2024, 0, 2, 3, 8).getTime() / 1000;
  for (const [value, expected] of [
    [
      { state: 'succeeded', started_at: started, finished_at: finished },
      'Last sync: 02 Jan 2024, 03:08 (succeeded)',
    ],
    [
      { state: 'running', started_at: started, finished_at: 0 },
      'Last sync: 02 Jan 2024, 03:04 (running)',
    ],
    [{ state: 'interrupted', started_at: started }, 'Last sync: 02 Jan 2024, 03:04 (interrupted)'],
    [{ state: 'failed' }, 'Last sync: failed'],
  ]) {
    const view = await mountView('features/plugins/PluginActionStatus.vue', {
      props: { pluginId: 'fixture', action: 'sync', refresh: 0 },
      request: () => value,
    });
    assert.equal(
      view.element.querySelector('dl').textContent.trim().replace(/\s+/g, ' '),
      expected,
    );
    assert.equal(view.element.querySelectorAll('dl > div').length, 1);
    assert.doesNotMatch(view.element.textContent, /Started:|Finished:|Outcome:|Invalid Date/);
    view.unmount();
  }
});

test('sync outcomes use semantic colors and normal text spacing', async () => {
  for (const state of ['succeeded', 'failed', 'never', 'running', 'interrupted']) {
    for (const finished_at of [0, new Date(2024, 0, 2, 3, 8).getTime() / 1000]) {
      const view = await mountView('features/plugins/PluginActionStatus.vue', {
        props: { pluginId: 'fixture', action: 'sync', refresh: 0 },
        request: () => ({ state, finished_at }),
      });
      const value = view.element.querySelector('dd');
      const outcome = value.querySelector('span');
      assert.equal(outcome.textContent, state);
      assert.equal(outcome.classList.contains('text-success'), state === 'succeeded');
      assert.equal(outcome.classList.contains('text-error'), state === 'failed');
      assert.equal(view.element.querySelector('dt').classList.contains('mr-1'), false);
      assert.equal(value.textContent.includes('\u00a0'), false);
      assert.match(value.textContent, /^ /);
      assert.doesNotMatch(value.textContent, /^ {2}/);
      view.unmount();
    }
  }
});
