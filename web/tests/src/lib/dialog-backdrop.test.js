import assert from 'node:assert/strict';
import { test } from 'vitest';
import { createBackdropDismissal, scrollDialogBackdrop } from '../../../src/lib/dialog-backdrop.ts';

function fixture() {
  const dialog = {
    getBoundingClientRect: () => ({ left: 100, right: 500, top: 100, bottom: 500 }),
  };
  let closed = 0;
  return {
    backdrop: createBackdropDismissal(() => closed++),
    event: (clientX, clientY, target = dialog) => ({
      clientX,
      clientY,
      target,
      currentTarget: dialog,
    }),
    closed: () => closed,
  };
}

test('only a complete backdrop click dismisses a dialog', () => {
  const f = fixture();
  f.backdrop.click(f.event(50, 200));
  assert.equal(f.closed(), 0);
  for (const position of [
    [50, 200],
    [550, 200],
    [200, 50],
    [200, 550],
  ]) {
    f.backdrop.pointerDown(f.event(...position));
    f.backdrop.click(f.event(...position));
  }
  assert.equal(f.closed(), 4);
  f.backdrop.click(f.event(50, 200));
  assert.equal(f.closed(), 4);
});

test('dialog padding, borders, and descendant controls stay open', () => {
  const f = fixture();
  for (const position of [
    [100, 200],
    [500, 200],
    [200, 100],
    [200, 500],
    [200, 200],
  ]) {
    f.backdrop.pointerDown(f.event(...position));
    f.backdrop.click(f.event(...position));
  }
  const nestedDialog = {};
  f.backdrop.pointerDown(f.event(50, 200, nestedDialog));
  f.backdrop.click(f.event(50, 200, nestedDialog));
  assert.equal(f.closed(), 0);
});

test('drags across the edge and cancelled gestures do not dismiss', () => {
  const f = fixture();
  f.backdrop.pointerDown(f.event(200, 200, {}));
  f.backdrop.click(f.event(50, 200));
  f.backdrop.pointerDown(f.event(50, 200));
  f.backdrop.click(f.event(200, 200));
  f.backdrop.pointerDown(f.event(50, 200));
  f.backdrop.pointerCancel();
  f.backdrop.click(f.event(50, 200));
  f.backdrop.pointerDown(f.event(50, 200));
  f.backdrop.click(f.event(50, 200, {}));
  assert.equal(f.closed(), 0);
});

test('backdrop wheel gestures scroll dialog content in pixels, lines and pages', () => {
  const dialog = { scrollTop: 0, scrollLeft: 0, clientHeight: 300, clientWidth: 500 };
  const content = { scrollTop: 100, scrollLeft: 0, clientHeight: 200, clientWidth: 640 };
  const event = (deltaY, deltaMode = 0, overrides = {}) => ({
    target: dialog,
    currentTarget: dialog,
    deltaY,
    deltaX: 2,
    deltaMode,
    preventDefault() {
      this.defaultPrevented = true;
    },
    ...overrides,
  });
  const pixels = event(50);
  scrollDialogBackdrop(pixels, null);
  assert.equal(pixels.defaultPrevented, true);
  assert.equal(dialog.scrollTop, 50);
  assert.equal(dialog.scrollLeft, 2);
  scrollDialogBackdrop(event(-2, 1), content);
  assert.equal(content.scrollTop, 68);
  assert.equal(content.scrollLeft, 32);
  scrollDialogBackdrop(event(1, 2), content);
  assert.equal(content.scrollTop, 268);
  assert.equal(content.scrollLeft, 1312);
  assert.equal(dialog.scrollTop, 50);
  for (const overrides of [{ target: {} }, { ctrlKey: true }, { defaultPrevented: true }]) {
    const ignored = event(50, 0, overrides);
    let prevented = false;
    ignored.preventDefault = () => {
      prevented = true;
    };
    scrollDialogBackdrop(ignored, content);
    assert.equal(prevented, false);
    assert.equal(content.scrollTop, 268);
  }
});
