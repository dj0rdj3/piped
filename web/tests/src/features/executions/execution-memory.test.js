import assert from 'node:assert/strict';
import { Buffer } from 'node:buffer';
import { test } from 'vitest';
import {
  appendHistoryPage,
  appendOutputChunks,
  createOutputBuffer,
  expandOutputHistory,
  historyCursor,
  prependOutputPage,
  readTerminalOutput,
  releaseInactiveOutput,
} from '../../../../src/features/executions/execution-output.ts';

function chunk(id, text = 'x'.repeat(4096)) {
  return { id, data: Buffer.from(text).toString('base64') };
}

test('paused terminal output keeps a bounded reading window and preserves its first byte', () => {
  const buffer = createOutputBuffer();
  appendOutputChunks(buffer, [chunk(1, 'READING ANCHOR\n')]);
  expandOutputHistory(buffer);
  for (let id = 2; id <= 1025; id++) {
    appendOutputChunks(buffer, [chunk(id)]);
  }
  assert.ok(buffer.history.bytes <= 1048576);
  assert.ok(buffer.history.text.length <= 1048576);
  assert.match(buffer.history.text, /^READING ANCHOR\n/);
  assert.deepEqual(historyCursor(buffer), { before: 1, offset: 0 });
  assert.equal(buffer.history.hasLater, true);
  assert.equal(buffer.bytes, 262144);
  assert.equal(buffer.after, 1025);
});

test('tiny output packets cannot grow unbounded chunk metadata in either window', () => {
  const buffer = createOutputBuffer();
  appendOutputChunks(buffer, [chunk(1, 'a')]);
  expandOutputHistory(buffer);
  for (let id = 2; id <= 6000; id++) {
    appendOutputChunks(buffer, [chunk(id, 'b')]);
  }
  assert.equal(buffer.chunks.length, 4096);
  assert.equal(buffer.history.chunks.length, 4096);
  assert.equal(buffer.history.hasLater, true);
  assert.equal(buffer.hasEarlier, true);
  assert.equal(buffer.after, 6000);
});

test('older and newer windows expose every byte without growing retained memory', () => {
  const buffer = createOutputBuffer();
  const pages = (start, end) =>
    Array.from({ length: end - start + 1 }, (_, index) => chunk(start + index));
  appendOutputChunks(buffer, pages(1, 320));
  expandOutputHistory(buffer);
  prependOutputPage(buffer, { chunks: pages(65, 256), has_more: true });
  assert.equal(buffer.history.bytes, 1048576);
  let measured = 0;
  prependOutputPage(buffer, { chunks: pages(1, 64), has_more: false }, (text) => {
    measured = text.length;
  });
  assert.equal(measured, 1310720);
  assert.equal(buffer.history.bytes, 1048576);
  assert.equal(buffer.history.chunks[0].id, 1);
  assert.equal(buffer.history.chunks.at(-1).id, 256);
  assert.equal(buffer.history.hasEarlier, false);
  assert.equal(buffer.history.hasLater, true);
  appendHistoryPage(buffer, { chunks: pages(257, 320) }, (text) => {
    measured = text.length;
  });
  assert.equal(measured, 1310720);
  assert.equal(buffer.history.bytes, 1048576);
  assert.equal(buffer.history.chunks[0].id, 65);
  assert.equal(buffer.history.chunks.at(-1).id, 320);
  assert.equal(buffer.history.hasEarlier, true);
  assert.equal(buffer.history.hasLater, false);
  assert.equal(buffer.after, 320);
});

test('forward history rejects overlap and ignores live replay of already loaded newer bytes', () => {
  const buffer = createOutputBuffer();
  appendOutputChunks(buffer, [chunk(10, 'before\n')]);
  expandOutputHistory(buffer);
  assert.throws(() => appendHistoryPage(buffer, { chunks: [chunk(10, 'duplicate')] }), /overlaps/);
  appendHistoryPage(buffer, { chunks: [chunk(11, 'after\n')] });
  appendOutputChunks(buffer, [chunk(11, 'after\n')]);
  assert.equal(buffer.history.text, 'before\nafter\n');
  assert.deepEqual(
    buffer.history.chunks.map((value) => value.id),
    [10, 11],
  );
});

test('empty history can receive a forward page and byte-free pages do not alter its cursor', () => {
  const buffer = createOutputBuffer();
  expandOutputHistory(buffer);
  appendHistoryPage(buffer, { chunks: [chunk(1, 'available')] });
  assert.equal(buffer.history.text, 'available');
  assert.equal(appendHistoryPage(buffer, { chunks: [] }), 'available');
});

test('inactive terminal windows release bytes and reconstruct the exact bookmarked reading window', async () => {
  const buffers = new Map();
  const original = createOutputBuffer();
  appendOutputChunks(original, [
    { id: 2, offset: 2, data: Buffer.from('visible\n').toString('base64') },
  ]);
  original.loaded = true;
  original.viewport = { top: 120, left: 30, following: false };
  expandOutputHistory(original);
  buffers.set('original', original);
  for (let id = 3; id <= 11; id++) {
    const buffer = createOutputBuffer();
    appendOutputChunks(buffer, [chunk(id)]);
    buffer.loaded = true;
    buffers.set(String(id), buffer);
    releaseInactiveOutput(buffers, buffer);
  }
  assert.equal(original.loaded, false);
  assert.equal(original.text, '');
  assert.equal(original.chunks.length, 0);
  assert.equal(original.history, null);
  assert.deepEqual(original.viewport, { top: 120, left: 30, following: false });
  assert.ok([...buffers.values()].filter((value) => value.loaded).length <= 8);
  const paths = [];
  await readTerminalOutput(
    original,
    '/output',
    async (path) => {
      paths.push(path);
      return paths.length === 1
        ? { chunks: [chunk(20, 'current tail')], truncated: true }
        : { chunks: [chunk(1, 'older'), chunk(2, 'xxvisible\n')], has_more: false };
    },
    new AbortController().signal,
    () => {},
  );
  assert.deepEqual(paths, ['/output?tail=1', '/output?before=2&offset=10']);
  assert.equal(original.history.text, 'visible\n');
  assert.deepEqual(historyCursor(original), { before: 2, offset: 2 });
  assert.equal(original.history.hasLater, true);
  assert.equal(original.bookmark, undefined);
  assert.equal(original.text, 'current tail');
});

test('eviction keeps the selected window even when it is not the newest map entry', () => {
  const selected = createOutputBuffer();
  selected.loaded = true;
  appendOutputChunks(selected, [chunk(1, 'selected')]);
  const buffers = new Map([
    ['selected', selected],
    ['empty', createOutputBuffer()],
  ]);
  for (let id = 2; id <= 12; id++) {
    const buffer = createOutputBuffer();
    buffer.loaded = true;
    appendOutputChunks(buffer, [chunk(id)]);
    buffers.set(String(id), buffer);
  }
  releaseInactiveOutput(buffers, selected);
  assert.equal(selected.text, 'selected');
  assert.equal(selected.loaded, true);
});

test('bookmark restoration is bounded, rejects missing or stalled pages and follows cancellation', async () => {
  for (const scenario of ['missing', 'gap', 'stalled', 'budget', 'cancelled']) {
    const buffer = createOutputBuffer();
    buffer.bookmark = { before: 50, offset: 1, first: 1, firstOffset: 0, hasEarlier: false };
    const controller = new AbortController();
    let historyRequests = 0;
    const request = async (path) => {
      if (path.endsWith('tail=1')) {
        return { chunks: [chunk(100, 'tail')] };
      }
      historyRequests++;
      if (scenario === 'cancelled') {
        controller.abort();
      }
      if (scenario === 'missing') {
        return { chunks: [] };
      }
      if (scenario === 'gap') {
        return { chunks: [chunk(0, 'bad')] };
      }
      if (scenario === 'stalled') {
        return { chunks: [chunk(51, 'bad')] };
      }
      return { chunks: [chunk(50 - historyRequests, 'valid')], has_more: true };
    };
    let displayed = false;
    const operation = readTerminalOutput(buffer, '/output', request, controller.signal, () => {
      displayed = true;
    });
    if (scenario === 'cancelled') {
      await operation;
    } else {
      await assert.rejects(operation, /no longer available|did not advance|exceeded/);
    }
    assert.equal(displayed, false);
    assert.ok(buffer.bookmark);
    assert.ok(historyRequests <= 5);
  }
});
