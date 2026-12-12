import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountView, settle } from '../../../support/component.js';

const healthy = {
  ready: true,
  capacity_known: true,
  capacity_limited: false,
  available_disk_mib: 1024,
  minimum_disk_mib: 256,
};

test('storage notice reports low and unknown capacity, then clears after recovery', async () => {
  vi.useFakeTimers();
  let status = { ...healthy, ready: false, capacity_limited: true, available_disk_mib: 255 };
  const view = await mountView('features/capacity/StorageNotice.vue', {
    request: async (path, options) => {
      assert.equal(path, '/runtime');
      assert.equal(options.method, undefined);
      assert.equal(typeof options.signal.aborted, 'boolean');
      return status;
    },
  });
  assert.match(
    view.element.querySelector('[role="status"]').textContent,
    /255 MiB free;\s*256 MiB reserved/,
  );
  assert.match(view.element.textContent, /New runs are paused/);
  status = { ...status, capacity_known: false };
  await vi.advanceTimersByTimeAsync(30000);
  assert.match(view.element.textContent, /Storage capacity is unavailable/);
  assert.doesNotMatch(view.element.textContent, /255/);
  status = healthy;
  await vi.advanceTimersByTimeAsync(30000);
  assert.equal(view.element.querySelector('[role="status"]'), null);
});

test('storage polling retries transport failures and expires sessions without exposing private errors', async () => {
  vi.useFakeTimers();
  let mode = 'failure';
  const view = await mountView('features/capacity/StorageNotice.vue', {
    request: async (path) => {
      assert.equal(path, '/runtime');
      if (mode === 'failure') {
        throw new Error('private database and path details');
      }
      throw { status: 401, message: 'private session details' };
    },
  });
  assert.equal(view.element.textContent, '');
  mode = 'expired';
  await vi.advanceTimersByTimeAsync(30000);
  assert.deepEqual(view.events, [['signed-out']]);
  assert.doesNotMatch(view.element.textContent, /private/);
  assert.equal(vi.getTimerCount(), 0);
});

test('storage notices abort on unmount and ignore late successful or failed responses', async () => {
  for (const fails of [false, true]) {
    const pending = deferred();
    let signal;
    const view = await mountView('features/capacity/StorageNotice.vue', {
      request: (_path, options) => {
        signal = options.signal;
        return pending.promise;
      },
    });
    view.unmount();
    assert.equal(signal.aborted, true);
    if (fails) {
      pending.reject({ status: 401 });
    } else {
      pending.resolve({ ...healthy, capacity_limited: true });
    }
    await settle();
    assert.deepEqual(view.events, []);
    assert.equal(view.element.textContent, '');
  }
});
