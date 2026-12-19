import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { deferred, mountComponent, mountView, settle } from '../../../support/component.js';
import { click } from '../../../support/dom.js';
import { registerUnsavedChanges } from '../../../../src/lib/unsaved-changes.ts';
import { resourceRequest, user } from '../../../support/resources.js';

const available = {
  current: 'v1.0.0-beta5',
  available: {
    version: 'v1.0.0-beta6',
    url: 'https://github.com/dj0rdj3/piped/releases/tag/v1.0.0-beta6',
  },
  managed: true,
  phase: 'idle',
  message: '',
};

function button(element, label) {
  const found = [...element.querySelectorAll('button')].find(
    (item) => item.textContent.trim() === label,
  );
  assert.ok(found, `Missing button: ${label}`);
  return found;
}

test('the navbar opens an update modal and follows the restart until verified completion', async () => {
  vi.useFakeTimers();
  let status = available;
  const writes = [];
  const view = await mountView('App.vue', {
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user, updates: true };
      }
      if (path === '/update') {
        if (options?.method === 'POST') {
          writes.push(options.body);
          status = {
            ...available,
            phase: 'downloading',
            message: 'Downloading and verifying the update.',
          };
          return { accepted: true };
        }
        return status;
      }
      return resourceRequest(path, options);
    },
  });
  const nav = view.element.querySelector('nav');
  assert.equal(nav.firstElementChild.textContent.trim(), 'Update available');
  await click(button(nav, 'Update available'));
  const dialog = view.element.querySelector('dialog');
  assert.equal(dialog.open, true);
  assert.match(dialog.textContent, /v1.0.0-beta5/);
  assert.match(dialog.textContent, /v1.0.0-beta6/);
  assert.match(dialog.textContent, /includes installed official plugins/);
  assert.match(dialog.textContent, /interrupt running\s+jobs/);
  await click(button(dialog, 'Update'));
  assert.deepEqual(writes, [{ version: 'v1.0.0-beta6' }]);
  assert.equal(button(dialog, 'Updating...').disabled, true);
  assert.match(dialog.querySelector('[role="status"]').textContent, /Downloading/);
  await click(button(dialog, 'Close'));
  assert.equal(view.element.querySelector('dialog'), null);
  status = { ...available, phase: 'checking', message: 'Waiting for the updated server.' };
  await vi.advanceTimersByTimeAsync(2000);
  await click(button(nav, 'Updating Piped'));
  assert.match(view.element.querySelector('dialog').textContent, /Waiting for the updated server/);
  status = {
    ...available,
    current: 'v1.0.0-beta6',
    available: { version: '', url: '' },
    phase: 'complete',
    message: 'Piped was updated successfully.',
  };
  await vi.advanceTimersByTimeAsync(2000);
  assert.match(view.element.querySelector('dialog').textContent, /updated successfully/);
  assert.ok(button(view.element, 'Reload Piped'));
  assert.equal(writes.length, 1);
  await click(view.element.querySelector('[aria-label="Close dialog"]'));
  assert.equal(view.element.querySelector('dialog'), null);
});

test('permission-blocked installs explain the problem without offering an update', async () => {
  const view = await mountView('features/updates/UpdateNotice.vue', {
    request: async () => ({
      ...available,
      managed: false,
      message:
        'One-click updates are blocked by executable permissions. Keep the Piped executable a regular file with mode 755; group or other write access is unsafe.',
    }),
  });
  await click(button(view.element, 'Update available'));
  assert.match(view.element.textContent, /blocked by executable permissions/);
  assert.match(view.element.textContent, /mode 755/);
  assert.equal(
    [...view.element.querySelectorAll('button')].some(
      (item) => item.textContent.trim() === 'Update',
    ),
    false,
  );
  const current = await mountView('features/updates/UpdateNotice.vue', {
    request: async () => ({ ...available, available: { version: '' } }),
  });
  assert.equal(current.element.querySelector('button'), null);
});

test('duplicate clicks and unsaved drafts cannot admit a second update or reload', async () => {
  const pending = deferred();
  const reload = vi.fn();
  const writes = [];
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
    browser: { location: { reload }, confirm: () => false },
    request: (path, options) => {
      assert.equal(path, '/update');
      if (options?.method === 'POST') {
        writes.push(options.body);
        return pending.promise;
      }
      return available;
    },
  });
  await settle();
  const guard = registerUnsavedChanges(() => true);
  await fixture.state.start();
  fixture.state.reload();
  assert.equal(writes.length, 0);
  assert.equal(reload.mock.calls.length, 0);
  guard();
  fixture.state.reload();
  assert.equal(reload.mock.calls.length, 1);
  const update = fixture.state.start();
  await fixture.state.start();
  assert.equal(writes.length, 1);
  pending.resolve({ accepted: true });
  await update;
  fixture.state.status = { ...available, phase: 'downloading' };
  await fixture.state.start();
  assert.equal(writes.length, 1);
});

test('reconnect failures remain visible, never retry the update, and clear after rollback', async () => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date('2026-12-07T12:00:00Z'));
  let status = available;
  let offline = false;
  let writes = 0;
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
    request: async (_path, options) => {
      if (options?.method === 'POST') {
        writes++;
        offline = true;
        throw Object.assign(new Error('Lost acknowledgement.'), { status: 0 });
      }
      if (offline) {
        throw Object.assign(new Error('Offline.'), { status: 0 });
      }
      return status;
    },
  });
  await settle();
  await fixture.state.start();
  assert.match(fixture.state.error, /Waiting for Piped to reconnect/);
  await vi.advanceTimersByTimeAsync(122000);
  assert.match(fixture.state.error, /has not reconnected/);
  assert.equal(writes, 1);
  offline = false;
  status = {
    ...available,
    phase: 'rolled_back',
    message: 'The previous version has been restored.',
  };
  await vi.advanceTimersByTimeAsync(2000);
  assert.equal(fixture.state.error, '');
  assert.equal(fixture.state.status.phase, 'rolled_back');
  assert.equal(writes, 1);
});

test('authentication failures emit sign-out and failed checks do not disrupt the application', async () => {
  for (const stage of ['check', 'start']) {
    const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
      request: async (_path, options) => {
        if (stage === 'check' || options?.method === 'POST') {
          throw Object.assign(new Error('Expired'), { status: 401 });
        }
        return available;
      },
    });
    await settle();
    if (stage === 'start') {
      await fixture.state.start();
    }
    assert.deepEqual(fixture.events, [['signed-out']]);
    fixture.unmount();
  }
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
    request: async () => {
      throw new Error('Release service unavailable.');
    },
  });
  await settle();
  assert.equal(fixture.state.error, '');
  fixture.state.open = true;
  await fixture.state.refresh();
  assert.equal(fixture.state.error, 'Release service unavailable.');
});

test('late and superseded responses cannot change state or poll after unmount', async () => {
  for (const failure of [false, true]) {
    const pending = deferred();
    const request = vi.fn(() => pending.promise);
    const fixture = await mountComponent('features/updates/UpdateNotice.vue', { request });
    fixture.unmount();
    if (failure) {
      pending.reject(new Error('Late failure'));
    } else {
      pending.resolve(available);
    }
    await settle();
    await fixture.state.refresh();
    assert.equal(request.mock.calls.length, 1);
    assert.equal(fixture.state.status, null);
  }
  const pending = [deferred(), deferred(), deferred()];
  let count = 0;
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
    request: () => pending[count++].promise,
  });
  const second = fixture.state.refresh();
  const third = fixture.state.refresh();
  pending[0].resolve({ ...available, phase: 'complete' });
  pending[1].reject(new Error('Superseded request failed'));
  pending[2].resolve(available);
  await Promise.all([second, third]);
  assert.equal(fixture.state.status.phase, 'idle');
  assert.equal(fixture.state.error, '');
});

test('a notification discovered after restart displays its existing progress', async () => {
  for (const [phase, message] of [
    ['rolling_back', 'Restoring the previous version.'],
    ['backing_up', 'Creating and verifying an encrypted installation checkpoint.'],
  ]) {
    const view = await mountView('features/updates/UpdateNotice.vue', {
      request: async () => ({ ...available, phase, message }),
    });
    await click(button(view.element, 'Updating Piped'));
    assert.equal(view.element.querySelector('[role="status"]').textContent.trim(), message);
  }
});

test('restart connection failures render as text in the update dialog', async () => {
  let accepted = false;
  const view = await mountView('features/updates/UpdateNotice.vue', {
    request: async (_path, options) => {
      if (options?.method === 'POST') {
        accepted = true;
        return { accepted: true };
      }
      if (accepted) {
        throw new Error('Offline.');
      }
      return available;
    },
  });
  await click(button(view.element, 'Update available'));
  await click(button(view.element, 'Update'));
  assert.match(
    view.element.querySelector('[role="alert"]').textContent,
    /Waiting for Piped to reconnect/,
  );
});

test('an expired update session returns the app to sign-in', async () => {
  const view = await mountView('App.vue', {
    request: async (path, options) => {
      if (path === '/auth/me') {
        return { user, updates: true };
      }
      if (path === '/update') {
        throw Object.assign(new Error('Expired'), { status: 401 });
      }
      return resourceRequest(path, options);
    },
  });
  assert.equal(view.element.querySelector('aside'), null);
  assert.match(view.element.textContent, /Session expired. Sign in again./);
});

test('a rejected update keeps its error and a later release leaves the completed state', async () => {
  let status = { ...available, phase: 'checking', message: 'Checking readiness.' };
  let writes = 0;
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', {
    request: async (_path, options) => {
      if (options?.method === 'POST') {
        writes++;
        throw Object.assign(new Error('Updater unavailable.'), { status: 409 });
      }
      return status;
    },
  });
  await settle();
  assert.equal(fixture.state.following, true);
  status = { ...available, phase: 'complete', message: 'Updated successfully.' };
  await fixture.state.refresh();
  assert.equal(fixture.state.following, true);
  status = { ...available, available: { version: 'v1.0.0-beta7' } };
  await fixture.state.refresh();
  assert.equal(fixture.state.following, false);
  await fixture.state.start();
  assert.equal(fixture.state.error, 'Updater unavailable.');
  assert.equal(writes, 1);
});

test('a fresh page hides the completed notification after reload', async () => {
  const view = await mountView('features/updates/UpdateNotice.vue', {
    request: async () => ({
      ...available,
      available: { version: '' },
      phase: 'complete',
      message: 'Updated successfully.',
    }),
  });
  assert.equal(view.element.querySelector('button'), null);
});

test('late update acknowledgements cannot change retired state or restart polling', async () => {
  for (const outcome of ['success', 'expired', 'offline']) {
    const pending = deferred();
    const request = vi.fn((_path, options) =>
      options?.method === 'POST' ? pending.promise : available,
    );
    const fixture = await mountComponent('features/updates/UpdateNotice.vue', { request });
    await settle();
    const update = fixture.state.start();
    fixture.unmount();
    if (outcome === 'success') {
      pending.resolve({ accepted: true });
    } else {
      pending.reject(
        Object.assign(new Error('Late response'), { status: outcome === 'expired' ? 401 : 0 }),
      );
    }
    await update;
    await settle();
    assert.deepEqual(fixture.events, []);
    assert.equal(fixture.state.following, false);
    assert.equal(request.mock.calls.length, 2);
  }
});

test('an expired retry stops after one sign-out without a further status request', async () => {
  const request = vi.fn((_path, options) => {
    if (options?.method === 'POST') {
      throw Object.assign(new Error('Expired'), { status: 401 });
    }
    return { ...available, phase: 'failed', message: 'Verification failed.' };
  });
  const fixture = await mountComponent('features/updates/UpdateNotice.vue', { request });
  await settle();
  await fixture.state.start();
  assert.deepEqual(fixture.events, [['signed-out']]);
  assert.equal(request.mock.calls.length, 2);
});
