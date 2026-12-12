import assert from 'node:assert/strict';
import { test } from 'vitest';
import { randomUUID } from 'node:crypto';
import { markRaw } from 'vue';
import { mountComponent } from '../../../support/component.js';
import { confirmDiscardChanges } from '../../../../src/lib/unsaved-changes.ts';

const props = {
  plugin: { manifest: { id: 'fixture', actions: ['echo'] } },
  view: { id: 'main' },
  component: { id: 'custom', label: 'Custom', height: 300 },
  invoke: async () => ({}),
};

async function mountFrame(connectionAllowlist) {
  const sources = [];
  const messages = [];
  const frameListeners = new Map();
  const listeners = new Map();
  const frame = markRaw({
    contentWindow: { postMessage: (...args) => messages.push(args) },
    set src(value) {
      sources.push(value);
    },
    addEventListener: (name, callback) => frameListeners.set(name, callback),
    removeEventListener: (name) => frameListeners.delete(name),
  });
  if (connectionAllowlist !== undefined) {
    frame.connectionAllowlist = connectionAllowlist;
  }
  const fixture = await mountComponent('features/plugins/PluginFrame.vue', {
    props,
    browser: {
      crypto: { randomUUID },
      getComputedStyle: () => ({ getPropertyValue: () => '' }),
      addEventListener: (name, callback) => listeners.set(name, callback),
      removeEventListener: (name) => listeners.delete(name),
    },
    prepare: (state) => {
      state.frame.value = frame;
    },
  });
  return { ...fixture, frame, sources, messages, listeners, frameListeners };
}

test('custom views use the trusted renderer without requiring experimental browser APIs', async () => {
  for (const value of [undefined, '', '(response-origin)']) {
    const fixture = await mountFrame(value);
    try {
      assert.equal(fixture.sources.length, 1);
      assert.match(
        fixture.sources[0],
        /^\/api\/plugins\/fixture\/views\/main\/custom#[0-9a-f-]{36}$/,
      );
      assert.deepEqual(fixture.messages, []);
    } finally {
      fixture.unmount();
    }
  }
});

test('experimental connection allowlist support does not change the renderer path', async (t) => {
  const fixture = await mountFrame('()');
  t.onTestFinished(fixture.unmount);
  assert.equal(fixture.sources.length, 1);
  assert.match(fixture.sources[0], /^\/api\/plugins\/fixture\/views\/main\/custom#[0-9a-f-]{36}$/);
});

test('only an authenticated custom document can mark a view dirty and unmount releases its guard', async () => {
  const fixture = await mountFrame('()');
  try {
    const browser = { confirm: () => false };
    const port = { postMessage() {}, start() {}, close() {} };
    fixture.frameListeners.get('load')();
    const ready = {
      source: {},
      origin: 'null',
      data: {
        type: 'piped-plugin-ready',
        challenge: fixture.messages[0][0].challenge,
        document: '/api/plugins/fixture/views/main/custom',
        token: fixture.sources[0].split('#')[1],
      },
      ports: [port],
    };
    fixture.listeners.get('message')(ready);
    assert.equal(port.onmessage, undefined);
    assert.equal(confirmDiscardChanges(browser), true);
    fixture.listeners.get('message')({ ...ready, source: fixture.frame.contentWindow });
    await port.onmessage({ data: { type: 'dirty', dirty: true } });
    assert.equal(confirmDiscardChanges(browser), false);
    await port.onmessage({ data: { type: 'dirty', dirty: false } });
    assert.equal(confirmDiscardChanges(browser), true);
    await port.onmessage({ data: { type: 'dirty', dirty: true } });
  } finally {
    fixture.unmount();
  }
  assert.equal(confirmDiscardChanges({ confirm: () => false }), true);
});
