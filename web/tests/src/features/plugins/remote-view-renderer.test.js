import assert from 'node:assert/strict';
import { createVNode, nextTick } from 'vue';
import { test } from 'vitest';
import { createPluginRenderer } from '../../../../src/features/plugins/remote-view-renderer.ts';

const text = (id, data) => ({ id, type: 3, data });
const element = (id, name, attributes = {}, children = []) => ({
  id,
  type: 1,
  element: name,
  attributes,
  children,
});
function fixture(t) {
  const root = document.createElement('section');
  document.body.append(root);
  const messages = [];
  const renderer = createPluginRenderer(root, (packet) => messages.push(packet));
  t.onTestFinished(() => {
    renderer.close();
    root.remove();
  });
  return { root, messages, renderer };
}

test('an explicitly cleared single select stays empty in the native control', async (t) => {
  const { root, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element(
        'choice',
        'select',
        {
          'data-piped-selection-set': '-1',
        },
        [
          element('empty', 'option', { value: '' }, [text('empty-label', 'Empty value')]),
          element('other', 'option', { value: 'other' }, [text('other-label', 'Other')]),
        ],
      ),
      0,
    ],
  ]);
  await nextTick();
  const select = root.querySelector('select');
  assert.equal(select.selectedIndex, -1, 'an empty-valued option must not replace no selection');
  renderer.mutate([
    [3, 'other', 'selected', '', 1],
    [3, 'choice', 'data-piped-selection-set', '1', 1],
  ]);
  await nextTick();
  assert.equal(select.selectedIndex, 1);
  assert.equal(select.value, 'other');
  renderer.mutate([
    [3, 'other', 'selected', undefined, 1],
    [3, 'choice', 'data-piped-selection-set', '-1', 1],
  ]);
  await nextTick();
  assert.equal(select.selectedIndex, -1);
});

test('select reconciliation preserves option state across marker types and multiple choices', async (t) => {
  const { root, renderer } = fixture(t);
  const cases = ['bad', '-2', '8192', '1.5', true, undefined, 'multiple'];
  const nodes = cases.map((selection, index) =>
    element(
      `choice-${index}`,
      'select',
      {
        ...(selection === 'multiple'
          ? { multiple: '', 'data-piped-selection-set': '0' }
          : { 'data-piped-selection-set': selection }),
      },
      [
        element(`first-${index}`, 'option', {
          value: 'a',
          ...(selection === 'multiple' ? { selected: '' } : {}),
        }),
        element(`second-${index}`, 'option', { value: 'b', selected: '' }),
      ],
    ),
  );
  renderer.mutate(nodes.map((node, index) => [0, '~', node, index]));
  await nextTick();
  for (const [index, select] of [...root.querySelectorAll('select')].entries()) {
    assert.deepEqual(
      [...select.selectedOptions].map((option) => option.value),
      index === 6 ? ['a', 'b'] : ['b'],
    );
  }
});

test('changing options preserves the selected node and clearing its removal stays explicit', async (t) => {
  const { root, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element('choice', 'select', { 'data-piped-selection-set': '1' }, [
        element('a', 'option', { value: 'a' }),
        element('b', 'option', { value: 'b', selected: '' }),
        element('c', 'option', { value: 'c' }),
      ]),
      0,
    ],
  ]);
  await nextTick();
  const select = root.querySelector('select');
  assert.equal(select.value, 'b');
  renderer.mutate([[0, 'choice', element('first', 'option', { value: 'first' }), 0]]);
  await nextTick();
  assert.equal(select.value, 'b');
  assert.equal(select.selectedIndex, 2, 'the marker cannot replace selection by node identity');
  renderer.mutate([[1, 'choice', 2]]);
  await nextTick();
  assert.equal(
    select.selectedIndex,
    -1,
    'an explicitly selected removed option has no replacement',
  );
});

test('changing select modes preserves the selection without applying a stale index', async (t) => {
  const { root, renderer, messages } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element(
        'mode',
        'select',
        { 'data-piped-node': '20', 'data-piped-selection-set': '1' },
        ['a', 'b', 'c'].map((value) =>
          element(value, 'option', { value, ...(value === 'b' ? { selected: '' } : {}) }),
        ),
      ),
      0,
    ],
  ]);
  await nextTick();
  const select = root.querySelector('select');
  assert.equal(select.value, 'b');
  renderer.mutate([[3, 'mode', 'multiple', '', 1]]);
  await nextTick();
  assert.equal(root.querySelector('select'), select);
  assert.deepEqual(
    Array.from(select.selectedOptions, (option) => option.value),
    ['b'],
  );
  select.dispatchEvent(new Event('change', { bubbles: true }));
  assert.deepEqual(messages.at(-1).selectedIndices, [1]);

  // The worker normalizes the single choice. Its last option still has the
  // same selected attribute, so Vue need not patch that option's property.
  renderer.mutate([
    [3, 'a', 'selected', '', 1],
    [3, 'b', 'selected', undefined, 1],
    [3, 'c', 'selected', '', 1],
    [3, 'mode', 'data-piped-selection-set', '0', 1],
  ]);
  await nextTick();
  assert.deepEqual(
    Array.from(select.selectedOptions, (option) => option.value),
    ['a', 'c'],
  );
  renderer.mutate([
    [3, 'mode', 'multiple', undefined, 1],
    [3, 'a', 'selected', undefined, 1],
    [3, 'mode', 'data-piped-selection-set', '2', 1],
  ]);
  await nextTick();
  assert.equal(select.value, 'c');
  select.dispatchEvent(new Event('change', { bubbles: true }));
  assert.deepEqual(messages.at(-1).selectedIndices, [2]);
});

test('remote mutations preserve live controls, focus and user input while updating other content', async (t) => {
  const { root, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element('form', 'div', {}, [
        element('input', 'input', { 'data-piped-node': '7', value: 'initial' }),
        text('result', 'Waiting'),
      ]),
      0,
    ],
  ]);
  await nextTick();
  const input = root.querySelector('input');
  input.value = 'unsaved draft';
  input.focus();
  input.setSelectionRange(3, 3);
  renderer.mutate([[2, 'result', 'Complete']]);
  await nextTick();
  assert.equal(root.querySelector('input'), input);
  assert.equal(document.activeElement, input);
  assert.equal(input.value, 'unsaved draft');
  assert.equal(input.selectionStart, 3);
  assert.match(root.textContent, /Complete/);
  renderer.mutate([[1, 'form', 1]]);
  await nextTick();
  assert.equal(root.textContent, '');
});

test('forged DOM operations cannot create executable elements, navigation or executable properties', async (t) => {
  const { root, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element(
        'safe',
        'div',
        {
          onclick: 'globalThis.escaped=true',
          innerHTML: '<script>escape()</script>',
          srcdoc: '<script>escape()</script>',
        },
        [
          element('script', 'script', {}, [text('source', 'escape()')]),
          element('frame', 'iframe', { src: 'https://canary.invalid' }),
          element('link', 'a', { href: 'https://canary.invalid' }, [text('label', 'Inert link')]),
          { id: 'comment', type: 8, data: 'hidden' },
        ],
      ),
      0,
    ],
  ]);
  await nextTick();
  assert.equal(root.querySelector('script,iframe'), null);
  assert.equal(root.querySelector('[onclick],[srcdoc],[href]'), null);
  assert.equal(root.textContent, 'Inert link');
  assert.throws(() => renderer.mutate([[3, 'safe', 'click', null, 3]]));
});

test('native input and submit events carry only public input fields through the virtual DOM once', async (t) => {
  const { root, messages, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element('form', 'form', { 'data-piped-node': '5' }, [
        element('input', 'input', { 'data-piped-node': '7', value: 'initial' }),
      ]),
      0,
    ],
  ]);
  await nextTick();
  const input = root.querySelector('input');
  input.value = 'edited';
  input.dispatchEvent(new Event('input', { bubbles: true }));
  assert.equal(messages.length, 1);
  assert.equal(messages[0].node, '7');
  assert.equal(messages[0].value, 'edited');
  const event = new Event('submit', { bubbles: true, cancelable: true });
  root.querySelector('form').dispatchEvent(event);
  assert.equal(event.defaultPrevented, true);
  assert.equal(messages.length, 2);
  assert.equal(messages[1].value, '');
  input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, bubbles: true }));
  assert.equal(messages[2].key, 'Enter');
  assert.equal(messages[2].ctrlKey, true);
});

test('select events send all selected indices without exposing browser option objects', async (t) => {
  const { root, messages, renderer } = fixture(t);
  renderer.mutate([
    [
      0,
      '~',
      element('choices', 'select', { multiple: true, 'data-piped-node': '9' }, [
        element('first', 'option', { value: 'duplicate' }, [text('first-label', 'First')]),
        element('second', 'option', { value: 'duplicate' }, [text('second-label', 'Second')]),
        element('third', 'option', { value: 'other' }, [text('third-label', 'Third')]),
      ]),
      0,
    ],
  ]);
  await nextTick();
  const select = root.querySelector('select');
  select.options[1].selected = true;
  select.options[2].selected = true;
  select.dispatchEvent(new Event('change', { bubbles: true }));
  assert.equal(messages.length, 1);
  assert.deepEqual(messages[0].selectedIndices, [1, 2]);
  assert.equal(messages[0].value, 'duplicate');
  assert.equal(messages[0].node, '9');
  assert.equal(JSON.stringify(messages[0]).includes('Third'), false);
  select.options[1].selected = false;
  select.options[2].selected = false;
  select.dispatchEvent(new Event('change', { bubbles: true }));
  assert.deepEqual(messages[1].selectedIndices, []);
});

test('malformed, duplicate and deeply nested trees fail closed before browser rendering', (t) => {
  const { renderer } = fixture(t);
  for (const records of [
    null,
    [null],
    [[9, '~', null]],
    [[0, '~', { id: 'unknown-type', type: 7, data: 'invalid' }, 0]],
    [[0, '~', { id: '~', type: 3, data: 'bad' }, 0]],
    [[0, '~', element('events', 'div', {}, []), 0]],
  ]) {
    if (records?.[0]?.[2]?.id === 'events') {
      records[0][2].eventListeners = { click: 'execute' };
    }
    assert.throws(() => renderer.mutate(records));
  }
  renderer.mutate([[0, '~', element('existing', 'div'), 0]]);
  assert.throws(() => renderer.mutate([[0, '~', element('existing', 'div'), 0]]));
  const duplicate = element('dupe-root', 'div', {}, [text('same', 'a'), text('same', 'b')]);
  assert.throws(() => renderer.mutate([[0, '~', duplicate, 1]]));
  let deep = text('leaf', 'text');
  for (let i = 0; i < 50; i++) {
    deep = element(`depth-${i}`, 'div', {}, [deep]);
  }
  assert.throws(() => renderer.mutate([[0, '~', deep, 1]]));
});

test('individually valid packets cannot grow an excessive accumulated rendering tree', (t) => {
  const { renderer } = fixture(t);
  let first = element('join', 'div');
  let second = text('deep-leaf', 'safe');
  for (let index = 0; index < 25; index++) {
    first = element(`first-${index}`, 'div', {}, [first]);
    second = element(`second-${index}`, 'div', {}, [second]);
  }
  renderer.mutate([[0, '~', first, 0]]);
  assert.throws(() => renderer.mutate([[0, 'join', second, 0]]), /rendering limit/);
});

test('accumulated text is bounded across separate packets', (t) => {
  const { renderer } = fixture(t);
  renderer.mutate([[0, '~', text('first', 'a'.repeat(700000)), 0]]);
  assert.throws(
    () => renderer.mutate([[0, '~', text('second', 'b'.repeat(400000)), 1]]),
    /rendering limit/,
  );
});

for (const operation of ['initial node', 'text update']) {
  test(`forged Vue vnodes are rejected at the presentation boundary (${operation})`, async (t) => {
    const { root, renderer } = fixture(t);
    // A plugin can bundle Vue and serialize a vnode into an ordinary worker
    // packet. Text must remain text, even when its shape resembles trusted VDOM.
    const forged = JSON.parse(
      JSON.stringify(
        createVNode('div', {
          innerHTML: '<a id="forged-navigation" href="https://canary.invalid">Forged markup</a>',
        }),
      ),
    );
    if (operation === 'text update') {
      renderer.mutate([[0, '~', text('text', 'Safe text'), 0]]);
      await nextTick();
    }
    let rejected = false;
    try {
      renderer.mutate(
        operation === 'initial node'
          ? [[0, '~', { id: 'text', type: 3, data: forged }, 0]]
          : [[2, 'text', forged]],
      );
    } catch {
      rejected = true;
    }
    await nextTick();
    assert.equal(
      root.querySelector('#forged-navigation'),
      null,
      'worker text became DOM structure',
    );
    assert.equal(rejected, true, 'invalid text was accepted');
  });
}
