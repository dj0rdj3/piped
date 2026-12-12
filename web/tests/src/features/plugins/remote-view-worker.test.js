// @vitest-environment node
import assert from 'node:assert/strict';
import { afterEach, test, vi } from 'vitest';
import { startPluginWorker } from '../../../../src/features/plugins/remote-view-worker-entry.ts';
import { workerWindow } from '../../../../src/features/plugins/remote-worker-dom.ts';

afterEach(() => vi.useRealTimers());

function fixture(markup = '<input id="draft" value="initial"><p id="result">Waiting</p>') {
  const packets = [];
  let receive;
  const host = {
    postMessage(packet) {
      packets.push(globalThis.structuredClone(packet));
    },
    addEventListener(type, listener) {
      assert.equal(type, 'message');
      receive = (data) => listener({ data });
    },
  };
  startPluginWorker(host, markup);
  return { packets, host, receive, sdk: workerWindow.PipedPlugin };
}

test('worker SDK waits for one initialization and renders virtual markup without a browser document', async () => {
  const { packets, receive, sdk } = fixture();
  assert.equal(globalThis.document, workerWindow.document);
  assert.equal(workerWindow.parent, workerWindow);
  const dirty = sdk.setDirty(true);
  assert.equal(
    packets.some((packet) => packet.type === 'dirty'),
    false,
  );
  let loaded = 0;
  workerWindow.document.addEventListener('DOMContentLoaded', () => loaded++, { once: true });
  workerWindow.addEventListener('load', () => loaded++, { once: true });
  receive({ type: 'event', event: 'input', node: '1', value: 'before initialization' });
  receive({ type: 'unrecognized' });
  receive({ type: 'init', theme: { color: 'dark' } });
  assert.deepEqual(await sdk.ready, { color: 'dark' });
  await dirty;
  assert.equal(loaded, 2);
  receive({ type: 'init', theme: { color: 'changed' } });
  assert.deepEqual(await sdk.ready, { color: 'dark' });
  assert.equal(Object.isFrozen(sdk), true);
  assert.equal(packets.find((packet) => packet.type === 'dirty').dirty, true);
  assert.ok(packets.some((packet) => packet.type === 'render'));
});

test('SDK responses settle only their matching request and enforce input and in-flight limits', async () => {
  vi.useFakeTimers();
  const { packets, host, receive, sdk } = fixture();
  receive({ type: 'init' });
  for (const [action, input] of [
    [null, {}],
    ['echo', null],
    ['echo', []],
    ['echo', { value: 'x'.repeat(65536) }],
  ]) {
    await assert.rejects(sdk.invoke(action, input), /bounded JSON object/);
  }
  const first = sdk.invoke('echo', { value: 'public' });
  await Promise.resolve();
  const request = packets.find((packet) => packet.type === 'invoke');
  assert.equal(request.action, 'echo');
  assert.deepEqual(request.input, { value: 'public' });
  receive({ type: 'result', id: 999, data: 'unrelated' });
  receive({ type: 'result', id: request.id, data: { value: 'complete' } });
  assert.deepEqual(await first, { value: 'complete' });
  const rejected = sdk.invoke('denied');
  const failure = assert.rejects(rejected, /Capability denied/);
  await Promise.resolve();
  receive({ type: 'result', id: packets.at(-1).id, error: 'Capability denied' });
  await failure;
  const pending = Array.from({ length: 4 }, () => sdk.invoke('echo'));
  const timeouts = pending.map((promise) => assert.rejects(promise, /timed out/));
  await assert.rejects(sdk.invoke('echo'), /Too many pending/);
  receive(new Uint8Array(8));
  await vi.advanceTimersByTimeAsync(10000);
  await Promise.all(timeouts);
  host.postMessage = (packet) => {
    if (packet.type === 'invoke') {
      throw new Error('Channel closed');
    }
    packets.push(packet);
  };
  await assert.rejects(sdk.invoke('echo'), /Channel closed/);
  assert.equal(vi.getTimerCount(), 0);
});

test('Vue form submissions use cloneable JSON arrays and failed clones release their request', async () => {
  const { packets, receive, sdk } = fixture();
  receive({ type: 'init' });
  const { ref } = await import('vue');
  const choices = ref(['b', 'c']);
  for (let attempt = 0; attempt < 4; attempt++) {
    await assert.rejects(sdk.invoke('echo', { choices: choices.value }), {
      name: 'DataCloneError',
    });
  }
  const pending = sdk.invoke('echo', { choices: [...choices.value] });
  await Promise.resolve();
  const request = packets.findLast((packet) => packet.type === 'invoke');
  assert.deepEqual(request.input, { choices: ['b', 'c'] });
  receive({ type: 'result', id: request.id, data: { saved: true } });
  assert.deepEqual(await pending, { saved: true });
});

test('native control events update virtual controls and preserve keyboard modifiers', () => {
  const { receive } = fixture();
  const input = workerWindow.document.getElementById('draft');
  let observed;
  input.addEventListener('keydown', (event) => {
    observed = event;
  });
  receive({ type: 'init' });
  const event = {
    type: 'event',
    event: 'keydown',
    node: input.getAttribute('data-piped-node'),
    value: 'edited',
    checked: true,
    key: 'Enter',
    ctrlKey: true,
    altKey: false,
    shiftKey: true,
    metaKey: false,
  };
  receive(event);
  assert.equal(input.value, 'edited');
  assert.equal(input.checked, true);
  assert.equal(observed.target, input);
  assert.equal(observed.key, 'Enter');
  assert.equal(observed.ctrlKey, true);
  assert.equal(observed.shiftKey, true);
  receive({ ...event, node: '9999999999' });
  receive({ ...event, node: '1"] *' });
  receive({ ...event, event: 'error' });
  receive({ ...event, value: 'x'.repeat(65537) });
  assert.equal(input.value, 'edited');
});

test('virtual styles, form properties and function event handlers work without eval', async () => {
  const { receive } = fixture(
    '<button id="button" style="color: red; malformed;--accent:blue">Run</button>',
  );
  receive({ type: 'init' });
  const button = workerWindow.document.getElementById('button');
  assert.equal(button.style.color, 'red');
  assert.equal(button.style.getPropertyValue('--accent'), 'blue');
  assert.equal('backgroundColor' in button.style, true);
  button.style.backgroundColor = 'black';
  assert.equal(button.style.getPropertyValue('background-color'), 'black');
  button.style.setProperty('not a property', 'ignored');
  button.style.removeProperty('color');
  assert.equal(button.style.color, '');
  button.style.cssText = 'color:green';
  assert.equal(button.style.cssText, 'color:green');
  assert.equal(button.style[Symbol('unknown')], undefined);
  for (const name of ['checked', 'selected', 'disabled', 'required', 'multiple', 'readOnly']) {
    assert.equal(button[name], false);
    button[name] = true;
    assert.equal(button[name], true);
    button[name] = false;
    assert.equal(button[name], false);
  }
  assert.equal(button.value, '');
  button.value = 'saved';
  assert.equal(button.value, 'saved');
  let clicks = 0;
  button.onclick = () => clicks++;
  assert.equal(typeof button.onclick, 'function');
  button.dispatchEvent(new workerWindow.Event('click'));
  button.onclick = () => (clicks += 10);
  button.dispatchEvent(new workerWindow.Event('click'));
  button.onclick = 'untrusted string';
  button.dispatchEvent(new workerWindow.Event('click'));
  assert.equal(button.onclick, null);
  assert.equal(clicks, 11);
  await new Promise((resolve) =>
    workerWindow.requestAnimationFrame((time) => {
      assert.equal(typeof time, 'number');
      resolve();
    }),
  );
  const cancelled = workerWindow.requestAnimationFrame(() => assert.fail('cancelled callback ran'));
  workerWindow.cancelAnimationFrame(cancelled);
});

test('custom remote elements cannot request real browser methods', async () => {
  const { RemoteElement } = await import('@remote-dom/core/elements');
  workerWindow.customElements.define('method-fixture', class extends RemoteElement {});
  fixture('<method-fixture></method-fixture>');
  const element = workerWindow.document.querySelector('method-fixture');
  assert.throws(() => element.callRemoteMethod('focus'), /Browser methods are not available/);
});

test('virtual form defaults preserve text, selected options, Unicode and explicit value changes', () => {
  fixture(`<textarea id="notes">Saved \u65e5\nnotes</textarea>
    <input id="checkbox" type="checkbox"><input id="radio" type="radio">
    <select id="choice"><option disabled>Disabled</option><optgroup disabled><option>Blocked group</option></optgroup><option> First \t\n \u00a0value </option><option value="second">Second</option><option value="second">Duplicate</option></select>
    <select id="selected"><option value="a" selected>A</option><option value="b" selected>B</option></select>
    <select id="multiple" multiple><option selected>First</option><option selected>Second</option></select>
    <select id="listbox" size="4"><option>First</option></select>
    <select id="unselected" multiple><option>First</option></select>
    <select id="empty"></select><option id="empty-value" value="">Label</option>`);
  const get = (id) => workerWindow.document.getElementById(id);
  for (const [id, value] of Object.entries({
    notes: 'Saved \u65e5\nnotes',
    checkbox: 'on',
    radio: 'on',
    choice: 'First \u00a0value',
    selected: 'b',
    multiple: 'First',
    listbox: '',
    unselected: '',
    empty: '',
    'empty-value': '',
  })) {
    assert.equal(get(id).value, value, id);
  }
  get('notes').value = 'Edited \u65e5';
  assert.equal(get('notes').value, 'Edited \u65e5');
  get('choice').value = 'second';
  assert.equal(get('choice').value, 'second');
  assert.equal(get('choice').querySelectorAll('[selected]').length, 1);
  get('choice').value = 'unmatched';
  assert.equal(get('choice').value, '');
  assert.equal(get('choice').querySelectorAll('[selected]').length, 0);
  get('checkbox').value = 'explicit';
  assert.equal(get('checkbox').value, 'explicit');
});

test('browser select events retain every selected option in the virtual form', () => {
  const { receive } = fixture(
    '<select id="choices" multiple><option value="a">A</option><option value="b">B</option><option value="c">C</option></select>',
  );
  const select = workerWindow.document.getElementById('choices');
  let observed;
  select.addEventListener('change', () => {
    observed = [...select.querySelectorAll('option')]
      .filter((option) => option.selected)
      .map((option) => option.value);
  });
  receive({ type: 'init' });
  receive({
    type: 'event',
    event: 'change',
    node: select.getAttribute('data-piped-node'),
    value: 'b',
    selectedIndices: [1, 2],
  });
  assert.deepEqual(observed, ['b', 'c']);
  for (const selectedIndices of [undefined, '1', [-1], [3], [1.5], ['1']]) {
    receive({
      type: 'event',
      event: 'change',
      node: select.getAttribute('data-piped-node'),
      value: 'a',
      selectedIndices,
    });
    assert.deepEqual(observed, ['b', 'c']);
  }
  receive({
    type: 'event',
    event: 'change',
    node: select.getAttribute('data-piped-node'),
    value: '',
    selectedIndices: [],
  });
  assert.deepEqual(observed, []);
});

test('virtual select properties preserve defaults, explicit clearing and option selection', () => {
  const { receive } = fixture(
    '<select id="one"><option value="a">A</option><option value="b">B</option></select><option id="standalone">Separate</option>',
  );
  receive({ type: 'init' });
  const select = workerWindow.document.getElementById('one');
  assert.equal(select.options.length, 2);
  assert.equal(select.selectedIndex, 0);
  assert.equal(select.options[0].selected, true);
  assert.deepEqual(
    select.selectedOptions.map((option) => option.value),
    ['a'],
  );
  select.selectedIndex = 1;
  assert.equal(select.value, 'b');
  assert.equal(select.selectedIndex, 1);
  select.options[0].selected = true;
  assert.equal(select.value, 'a');
  assert.equal(select.options[1].selected, false);
  select.selectedIndex = -1;
  assert.equal(select.selectedIndex, -1);
  assert.deepEqual(select.selectedOptions, []);
  const option = workerWindow.document.getElementById('standalone');
  option.selected = true;
  assert.equal(option.selected, true);
  let changes = 0;
  select.addEventListener('change', () => changes++);
  receive({
    type: 'event',
    event: 'change',
    node: select.getAttribute('data-piped-node'),
    value: 'a',
    selectedIndices: [0, 1],
  });
  assert.equal(changes, 0);
  assert.equal(select.selectedIndex, -1);
});

test('individual option deselection clears a single select and preserves other choices', () => {
  const { receive } = fixture(
    '<select id="single"><option value="a">A</option><option value="b">B</option></select><select id="many" multiple><option value="a" selected>A</option><option value="b" selected>B</option></select>',
  );
  receive({ type: 'init' });
  const single = workerWindow.document.getElementById('single');
  assert.equal(single.selectedIndex, 0);
  single.options[0].selected = false;
  assert.equal(single.selectedIndex, -1);
  single.options[1].selected = true;
  single.options[0].selected = false;
  assert.equal(single.selectedIndex, 1);
  single.options[1].selected = false;
  assert.equal(single.selectedIndex, -1);
  const many = workerWindow.document.getElementById('many');
  many.options[0].selected = false;
  assert.deepEqual(
    many.selectedOptions.map((option) => option.value),
    ['b'],
  );
});

test('selection mode changes retain choices and normalize the worker form before another toggle', () => {
  const { receive } = fixture(
    '<select id="mode"><option value="a">A</option><option value="b">B</option><option value="c">C</option></select>',
  );
  receive({ type: 'init' });
  const select = workerWindow.document.getElementById('mode');
  const selected = () => select.selectedOptions.map((option) => option.value);
  select.multiple = true;
  assert.deepEqual(selected(), ['a'], 'the implicit single choice must become explicit');
  select.options[0].selected = false;
  select.options[1].selected = true;
  select.options[2].selected = true;
  select.multiple = false;
  assert.deepEqual(selected(), ['c']);
  select.multiple = true;
  assert.deepEqual(selected(), ['c'], 'a previous multiple choice must not return');
  select.multiple = true;
  assert.deepEqual(selected(), ['c'], 'setting the same mode preserves its state');
  select.selectedIndex = -1;
  select.multiple = false;
  assert.deepEqual(selected(), ['a'], 'a collapsed single select restores its initial choice');
});

test('precompiled Vue select models mount and retain single and multiple selections', async () => {
  const { receive } = fixture('<div id="models"></div>');
  receive({ type: 'init' });
  const Vue = await import('vue');
  const single = Vue.ref('b');
  const multiple = Vue.ref(['a', 'c']);
  const errors = [];
  const select = (id, value, many) =>
    Vue.withDirectives(
      Vue.h(
        'select',
        {
          id,
          multiple: many,
          'onUpdate:modelValue': (next) => (value.value = next),
        },
        ['a', 'b', 'c'].map((choice) => Vue.h('option', { value: choice }, choice)),
      ),
      [[Vue.vModelSelect, value.value]],
    );
  const app = Vue.createApp({
    render: () =>
      Vue.h('div', [
        select('single-model', single, false),
        select('multiple-model', multiple, true),
      ]),
  });
  app.config.errorHandler = (error) => errors.push(error.message);
  try {
    app.mount('#models');
    await Vue.nextTick();
    assert.deepEqual(errors, [], 'Vue form directives must not fail inside the virtual DOM');
    const one = workerWindow.document.getElementById('single-model');
    const many = workerWindow.document.getElementById('multiple-model');
    assert.equal(one.value, 'b');
    assert.deepEqual(
      [...many.querySelectorAll('option')]
        .filter((option) => option.selected)
        .map((option) => option.value),
      ['a', 'c'],
    );
    receive({
      type: 'event',
      event: 'change',
      node: one.getAttribute('data-piped-node'),
      value: 'c',
      selectedIndices: [2],
    });
    receive({
      type: 'event',
      event: 'change',
      node: many.getAttribute('data-piped-node'),
      value: 'b',
      selectedIndices: [1, 2],
    });
    await Vue.nextTick();
    assert.equal(single.value, 'c');
    assert.deepEqual(multiple.value, ['b', 'c']);
    assert.deepEqual(errors, []);
  } finally {
    app.unmount();
  }
});
