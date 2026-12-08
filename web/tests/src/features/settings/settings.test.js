import assert from 'node:assert/strict';
import { test } from 'vitest';
import { mountComponent, deferred } from '../../../support/component.js';
import { confirmDiscardChanges } from '../../../../src/lib/unsaved-changes.ts';
import {
  defaultSettings,
  terminalStyle,
} from '../../../../src/features/settings/terminal-settings.ts';
import {
  accentColors,
  resolveAccentColor,
} from '../../../../src/features/settings/accent-colors.ts';

const currentUser = { id: 1, settings: { ...defaultSettings } };
const browser = { addEventListener() {}, removeEventListener() {} };

test('accent drafts stay personal, participate in unsaved changes, and save with terminal preferences', async (t) => {
  const requests = [];
  const fixture = await mountComponent('features/settings/SettingsPage.vue', {
    props: { currentUser },
    browser,
    request: async (path, options) => {
      requests.push({ path, options });
      return { settings: options.body };
    },
  });
  t.onTestFinished(fixture.unmount);
  fixture.state.settings.accent_color = 'violet';
  assert.equal(fixture.state.dirty, true);
  assert.equal(currentUser.settings.accent_color, 'lime');
  assert.equal(confirmDiscardChanges({ confirm: () => false }), false);
  await fixture.state.save();
  assert.equal(requests[0].options.body.accent_color, 'violet');
  assert.equal(fixture.events[0][1].accent_color, 'violet');
  assert.equal(fixture.state.dirty, false);
  fixture.state.settings.accent_color = 'url(https://example.invalid)';
  assert.equal(fixture.state.valid, false);
  await fixture.state.save();
  assert.equal(requests.length, 1);
});

test('saved accent names resolve only to supported presets', () => {
  for (const color of accentColors) {
    assert.equal(resolveAccentColor(color.value), color.value);
  }
  for (const invalid of [undefined, null, '', 'Violet', 'url(https://example.invalid)']) {
    assert.equal(resolveAccentColor(invalid), 'lime');
  }
});

test('settings save once, preserve a failed draft, and clear the unsaved-change guard on success', async (t) => {
  const pending = [];
  const fixture = await mountComponent('features/settings/SettingsPage.vue', {
    props: { currentUser },
    browser,
    request(path, options) {
      const response = deferred();
      pending.push({ path, options, ...response });
      return response.promise;
    },
  });
  t.onTestFinished(fixture.unmount);
  const { state } = fixture;
  assert.equal(state.dirty, false);
  state.settings.terminal_font_size = 18;
  assert.equal(state.dirty, true);
  assert.equal(confirmDiscardChanges({ confirm: () => false }), false);
  const first = state.save();
  await state.save();
  assert.equal(pending.length, 1);
  assert.equal(pending[0].path, '/settings');
  assert.equal(pending[0].options.method, 'PUT');
  assert.deepEqual(pending[0].options.body, {
    accent_color: 'lime',
    terminal_font: 'system',
    terminal_font_size: 18,
  });
  pending[0].reject(new Error('Save failed'));
  await first;
  assert.equal(state.error, 'Save failed');
  assert.equal(state.settings.terminal_font_size, 18);
  assert.equal(state.dirty, true);
  assert.equal(currentUser.settings.terminal_font_size, 12);
  const retry = state.save();
  pending[1].resolve({ settings: pending[1].options.body });
  await retry;
  assert.equal(state.dirty, false);
  assert.equal(confirmDiscardChanges(browser), true);
  assert.equal(state.notice, 'Settings saved.');
  assert.deepEqual(fixture.events, [
    ['saved', { accent_color: 'lime', terminal_font: 'system', terminal_font_size: 18 }],
  ]);
});

test('invalid settings cannot submit and expired sessions sign out', async (t) => {
  let requests = 0;
  const fixture = await mountComponent('features/settings/SettingsPage.vue', {
    props: { currentUser },
    browser,
    request: async () => {
      requests++;
      throw Object.assign(new Error('Expired'), { status: 401 });
    },
  });
  t.onTestFinished(fixture.unmount);
  for (const size of ['', 9, 33, 12.5, NaN]) {
    fixture.state.settings.terminal_font_size = size;
    await fixture.state.save();
  }
  assert.equal(requests, 0);
  fixture.state.settings.terminal_font_size = 16;
  await fixture.state.save();
  assert.equal(requests, 1);
  assert.deepEqual(fixture.events, [['signed-out']]);
});

test('leaving settings aborts pending saves and suppresses late success and authentication errors', async () => {
  for (const success of [true, false]) {
    const pending = deferred();
    let signal;
    const fixture = await mountComponent('features/settings/SettingsPage.vue', {
      props: { currentUser },
      browser,
      request(_path, options) {
        signal = options.signal;
        return pending.promise;
      },
    });
    fixture.state.settings.terminal_font = 'menlo';
    const saving = fixture.state.save();
    fixture.unmount();
    assert.equal(signal.aborted, true);
    if (success) {
      pending.resolve({ settings: { terminal_font: 'menlo', terminal_font_size: 12 } });
    } else {
      pending.reject(Object.assign(new Error('Expired'), { status: 401 }));
    }
    await saving;
    assert.deepEqual(fixture.events, []);
    assert.equal(confirmDiscardChanges(browser), true);
  }
});

test('terminal styles use fixed font families and bounded integer sizes', () => {
  assert.deepEqual(terminalStyle(), { fontFamily: 'ui-monospace, monospace', fontSize: '12px' });
  assert.deepEqual(terminalStyle({ terminal_font: 'menlo', terminal_font_size: 20 }), {
    fontFamily: 'Menlo, monospace',
    fontSize: '20px',
  });
  assert.deepEqual(
    terminalStyle({ terminal_font: 'url(https://example.invalid)', terminal_font_size: 1e9 }),
    {
      fontFamily: 'ui-monospace, monospace',
      fontSize: '12px',
    },
  );
});
