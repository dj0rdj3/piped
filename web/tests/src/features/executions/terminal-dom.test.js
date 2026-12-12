import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView, settle } from '../../../support/component.js';
import { installTerminalLayout } from '../../../support/dom.js';

test('terminal renders escaped output, measures fonts, virtualizes and handles keyboard scrolling', async () => {
  const { observers, measureText } = installTerminalLayout();
  const text =
    '<script>unsafe</script>\n' +
    '\u754c'.repeat(200) +
    '\n' +
    Array.from({ length: 300 }, (_, index) => `row ${index}`).join('\n');
  const view = await mountView('features/executions/TerminalOutput.vue', {
    props: { text, following: false },
  });
  const terminal = view.element.firstElementChild;
  Object.defineProperty(terminal, 'scrollHeight', { value: 6000, configurable: true });
  assert.match(terminal.textContent, /<script>unsafe<\/script>/);
  assert.equal(terminal.querySelector('script'), null);
  assert.ok(terminal.textContent.length < text.length);
  assert.ok(measureText.mock.calls.some(([value]) => value === '\u754c'));
  assert.equal(observers[0].element, terminal);
  for (const [key, expected] of [
    ['ArrowDown', 19.5],
    ['ArrowUp', 0],
    ['PageDown', 320],
    ['PageUp', 0],
    ['End', 6000],
    ['Home', 0],
  ]) {
    const event = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true });
    terminal.dispatchEvent(event);
    await settle();
    assert.equal(event.defaultPrevented, true);
    assert.equal(terminal.scrollTop, expected);
  }
  const ordinary = new KeyboardEvent('keydown', { key: 'a', cancelable: true });
  terminal.dispatchEvent(ordinary);
  assert.equal(ordinary.defaultPrevented, false);
  terminal.scrollTop = 3000;
  terminal.dispatchEvent(new Event('scroll'));
  await settle();
  assert.doesNotMatch(terminal.textContent, /unsafe/);
  await view.setProps({ settings: { terminal_font: 'courier', terminal_font_size: 16 } });
  assert.equal(terminal.style.fontSize, '16px');
  observers[0].callback();
  await view.setProps({ following: true, text: text + '\nlast line' });
  assert.equal(terminal.scrollTop, 6000);
  view.unmount();
  assert.equal(observers[0].disconnected, true);
});

test('terminal remains readable without a canvas rendering context', async () => {
  const { observers } = installTerminalLayout();
  vi.mocked(HTMLCanvasElement.prototype.getContext).mockReturnValue(null);
  const view = await mountView('features/executions/TerminalOutput.vue', {
    props: { text: 'plain output' },
  });
  assert.equal(view.element.querySelector('pre').textContent, 'plain output');
  observers[0].callback();
  await view.setProps({ text: 'updated output' });
  assert.equal(view.element.querySelector('pre').textContent, 'updated output');
});

test('growing logs beyond the browser height limit preserves a paused reading position', async () => {
  installTerminalLayout();
  const text = 'line\n'.repeat(411000);
  const view = await mountView('features/executions/TerminalOutput.vue', {
    props: { text, following: false },
  });
  const terminal = view.element.firstElementChild;
  terminal.scrollTop = 100000;
  terminal.dispatchEvent(new Event('scroll'));
  await view.setProps({ text: text + 'next\n'.repeat(1000) });
  assert.equal(terminal.firstElementChild.style.height, '8000000px');
  assert.ok(terminal.scrollTop > 0 && terminal.scrollTop < 100000);
  assert.ok(terminal.querySelector('pre').textContent.length < 1000);
});

test('bounded history window changes retain logical reading anchors in both directions', async () => {
  installTerminalLayout();
  const view = await mountView('features/executions/TerminalOutput.vue', {
    props: { text: 'first\nsecond\nthird\n', following: false },
  });
  const component = view.instance.value;
  const terminal = component.element;
  terminal.scrollTop = 19.5;
  const previous = component.capturePosition();
  assert.deepEqual(previous, { top: 19.5, rows: 4 });
  const expandedRows = component.measureRows('older\nfirst\nsecond\nthird\n');
  await view.setProps({ text: 'older\nfirst\nsecond\n' });
  component.restorePosition(previous, expandedRows, false);
  assert.equal(terminal.scrollTop, 39);
  const forward = component.capturePosition();
  const fullRows = component.measureRows('older\nfirst\nsecond\nnewer\n');
  await view.setProps({ text: 'first\nsecond\nnewer\n' });
  component.restorePosition(forward, fullRows, true);
  assert.equal(terminal.scrollTop, 19.5);
  view.unmount();
  assert.equal(component.capturePosition().top, 0);
  component.restorePosition(forward, fullRows, true);
});
