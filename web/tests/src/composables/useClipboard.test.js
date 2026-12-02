import assert from 'node:assert/strict';
import { ref } from 'vue';
import { test, vi } from 'vitest';
import { useClipboard } from '../../../src/composables/useClipboard.js';
import { deferred, mountModel } from '../../support/component.js';

function dialog(t, writeText) {
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  const timers = new Map();
  let sequence = 0;
  const fixture = mountModel(
    (_props, _emit, _request, browser) => {
      vi.stubGlobal('window', browser);
      const text = ref('');
      const error = ref('');
      return { text, error, ...useClipboard(() => text.value, error, 'Select and copy manually.') };
    },
    {
      browser: {
        setTimeout(callback, delay) {
          assert.equal(delay, 2000);
          timers.set(++sequence, callback);
          return sequence;
        },
        clearTimeout(id) {
          timers.delete(id);
        },
      },
    },
  );
  let mounted = true;
  const unmount = () => {
    if (mounted) {
      fixture.unmount();
      mounted = false;
    }
  };
  t.onTestFinished(unmount);
  return {
    ...fixture,
    unmount,
    timers,
    expire() {
      for (const [id, callback] of timers) {
        timers.delete(id);
        callback();
      }
    },
  };
}

test('copying requires text, ignores repeated clicks and expires its feedback', async (t) => {
  const pending = deferred();
  const writeText = vi.fn().mockReturnValueOnce(pending.promise).mockResolvedValue();
  const fixture = dialog(t, writeText);
  await fixture.state.copy();
  assert.equal(writeText.mock.calls.length, 0);
  fixture.state.text = 'ssh-ed25519 PUBLIC fixture';
  const copying = fixture.state.copy();
  await fixture.state.copy();
  assert.equal(writeText.mock.calls.length, 1);
  assert.equal(fixture.state.copying, true);
  pending.resolve();
  await copying;
  assert.equal(fixture.state.copied, true);
  assert.equal(fixture.state.copying, false);
  fixture.expire();
  assert.equal(fixture.state.copied, false);
  await fixture.state.copy();
  assert.equal(fixture.timers.size, 1);
  await fixture.state.copy();
  assert.equal(fixture.timers.size, 1);
  fixture.unmount();
  assert.equal(fixture.timers.size, 0);
  await fixture.state.copy();
  assert.equal(writeText.mock.calls.length, 3);
});

test('denied clipboard access preserves the value and gives a safe manual fallback', async (t) => {
  const pending = deferred();
  const writeText = vi
    .fn()
    .mockRejectedValueOnce(new Error('private clipboard diagnostic'))
    .mockReturnValueOnce(pending.promise);
  const fixture = dialog(t, writeText);
  fixture.state.text = 'one-time fixture token';
  await fixture.state.copy();
  assert.equal(fixture.state.text, 'one-time fixture token');
  assert.equal(fixture.state.error, 'Select and copy manually.');
  assert.equal(fixture.state.copying, false);
  const retry = fixture.state.copy();
  assert.equal(fixture.state.error, '');
  pending.resolve();
  await retry;
  assert.equal(fixture.state.copied, true);
});

for (const outcome of ['success', 'failure']) {
  test(`closing a dialog ignores late clipboard ${outcome}`, async (t) => {
    const pending = deferred();
    const writeText = vi.fn().mockReturnValue(pending.promise);
    const fixture = dialog(t, writeText);
    fixture.state.text = 'fixture value';
    const copying = fixture.state.copy();
    fixture.unmount();
    if (outcome === 'success') {
      pending.resolve();
    } else {
      pending.reject(new Error('private diagnostic'));
    }
    await copying;
    assert.equal(fixture.state.copied, false);
    assert.equal(fixture.state.error, '');
    assert.equal(fixture.timers.size, 0);
    await fixture.state.copy();
    assert.equal(writeText.mock.calls.length, 1);
  });
}
