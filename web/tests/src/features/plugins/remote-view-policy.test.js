import assert from 'node:assert/strict';
import { test } from 'vitest';
import {
  boundedViewPacket,
  presentationAttributes,
  presentationElement,
} from '../../../../src/features/plugins/remote-view-policy.ts';

test('only inert presentation elements and explicitly supported form controls reach the browser DOM', () => {
  for (const name of ['div', 'style', 'input', 'svg', 'path', 'form', 'textarea']) {
    assert.equal(presentationElement(name), true, name);
  }
  for (const name of [
    'script',
    'iframe',
    'object',
    'embed',
    'link',
    'meta',
    'base',
    'foreignObject',
    'custom-execution',
  ]) {
    assert.equal(presentationElement(name), false, name);
  }
  const values = presentationAttributes('input', {
    id: 'field',
    class: 'wide',
    'aria-label': 'Name',
    'data-piped-node': '7',
    type: 'text',
    value: 'draft',
    disabled: false,
    maxlength: 30,
    onclick: 'fetch("https://canary.invalid")',
    href: 'https://canary.invalid',
    src: 'https://canary.invalid',
    srcdoc: '<script>run()</script>',
    innerHTML: '<img src=x onerror=run()>',
    constructor: 'attack',
    formAction: 'https://canary.invalid',
    autofocus: true,
  });
  assert.deepEqual(
    { ...values },
    {
      id: 'field',
      class: 'wide',
      'aria-label': 'Name',
      'data-piped-node': '7',
      type: 'text',
      value: 'draft',
      disabled: false,
      maxlength: 30,
    },
  );
  assert.equal(Object.getPrototypeOf(values), null);
});

test('network-bearing images, executable values and unsupported input types are dropped', () => {
  for (const src of [
    'https://canary.invalid/a',
    '//canary.invalid/a',
    'data:image/svg+xml,<svg/>',
    'data:text/html,<script/>',
  ]) {
    assert.deepEqual({ ...presentationAttributes('img', { src }) }, {});
  }
  const raster = 'data:image/png;base64,iVBORw0KGgo=';
  assert.equal(presentationAttributes('img', { src: raster }).src, raster);
  assert.deepEqual(
    {
      ...presentationAttributes('input', {
        type: 'file',
        value: () => 'secret',
        style: {},
        width: Infinity,
        title: 'x'.repeat(65537),
        height: null,
      }),
    },
    {},
  );
  assert.equal(presentationAttributes('span', { title: 'x'.repeat(65536) }).title.length, 65536);
});

test('worker packets have independent size, depth, width and cycle bounds', () => {
  assert.equal(boundedViewPacket({ request: 1, input: [true, false, null, undefined] }), true);
  assert.equal(boundedViewPacket('ok', 20), true);
  assert.equal(boundedViewPacket('too long', 20), false);
  assert.equal(boundedViewPacket({ ['x'.repeat(20)]: true }, 20), false);
  assert.equal(boundedViewPacket({ x: 1 }, 1), false);
  assert.equal(boundedViewPacket({ invoke() {} }), false);
  assert.equal(boundedViewPacket(Symbol('not cloneable')), false);
  assert.equal(boundedViewPacket(new Map([['hidden', 'data']])), false);
  assert.equal(boundedViewPacket(new Uint8Array(4)), false);
  assert.equal(boundedViewPacket(new ArrayBuffer(4)), false);
  assert.equal(boundedViewPacket(Object.assign(Object.create(null), { value: 'allowed' })), true);
  const cyclic = {};
  cyclic.self = cyclic;
  assert.equal(boundedViewPacket(cyclic), false);
  let deep = true;
  for (let i = 0; i < 66; i++) {
    deep = { child: deep };
  }
  assert.equal(boundedViewPacket(deep), false);
  assert.equal(boundedViewPacket(Array(8194).fill(null)), false);
});
