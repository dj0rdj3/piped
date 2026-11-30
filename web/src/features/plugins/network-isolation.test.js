import assert from 'node:assert/strict';
import test from 'node:test';
import { randomUUID } from 'node:crypto';
import { mountComponent } from '../../../test-support/component.js';

const props = {
  plugin: { manifest: { id: 'fixture', actions: ['echo'] } },
  view: { id: 'main' },
  component: { id: 'custom', label: 'Custom', height: 300 },
  invoke: async () => ({}),
};

async function mountFrame(connectionAllowlist) {
  const sources = [];
  const messages = [];
  const frame = {
    contentWindow: { postMessage: (...args) => messages.push(args) },
    set src(value) {
      sources.push(value);
    },
    addEventListener() {},
    removeEventListener() {},
  };
  if (connectionAllowlist !== undefined) {
    frame.connectionAllowlist = connectionAllowlist;
  }
  const fixture = await mountComponent('features/plugins/PluginFrame.vue', {
    props,
    browser: { crypto: { randomUUID }, addEventListener() {}, removeEventListener() {} },
    prepare: (state) => {
      state.frame.value = frame;
    },
  });
  return { ...fixture, sources, messages };
}

test('unsupported and inactive native isolation never load a plugin document', async () => {
  for (const value of [undefined, '', '(response-origin)']) {
    const fixture = await mountFrame(value);
    try {
      assert.deepEqual(fixture.sources, []);
      assert.deepEqual(fixture.messages, []);
      assert.equal(fixture.state.blocked, true);
    } finally {
      fixture.unmount();
    }
  }
});

test('custom views load only under the exact native empty connection requirement', async (t) => {
  const fixture = await mountFrame('()');
  t.after(fixture.unmount);
  assert.equal(fixture.state.blocked, false);
  assert.equal(fixture.sources.length, 1);
  assert.match(fixture.sources[0], /^\/api\/plugins\/fixture\/views\/main\/custom#[0-9a-f-]{36}$/);
});
