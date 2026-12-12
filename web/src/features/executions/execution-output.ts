import type {
  OutputBuffer,
  OutputChunk,
  DecodedChunk,
  OutputPage,
  APIClient,
} from '../../lib/contracts.d.ts';
import { appendTerminalOutput } from './terminal-output.ts';

export function createOutputBuffer(): OutputBuffer {
  return {
    text: '',
    cursor: 0,
    after: 0,
    decoder: new globalThis.TextDecoder(),
    escape: '',
    loaded: false,
    chunks: [],
    bytes: 0,
    hasEarlier: false,
    history: null,
  };
}

// Start at the visible tail, then continue by cursor. Drain a bounded number of
// pages immediately; a busy terminal can continue on the next immediate poll.
export async function readTerminalOutput(
  buffer: OutputBuffer,
  path: `/runs/${string}/hosts/${string}/output`,
  request: APIClient,
  signal: AbortSignal,
  onUpdate: () => Promise<void>,
) {
  if (buffer.complete) {
    return false;
  }
  for (let page = 0; page < 4; page++) {
    const tail = !buffer.loaded;
    const result = await request(`${path}?${tail ? 'tail=1' : `after=${buffer.after}`}`, {
      signal,
    });
    if (signal.aborted) {
      return false;
    }
    buffer.loaded = true;
    buffer.trimmed ||= !!result.truncated;
    buffer.hasEarlier ||= !!result.truncated;
    appendOutputChunks(buffer, result.chunks);
    await restoreOutputHistory(buffer, path, request, signal);
    if (signal.aborted) {
      return false;
    }
    await onUpdate();
    if (signal.aborted || tail || result.chunks.length < 16) {
      return false;
    }
  }
  return true;
}

function decodeChunk(chunk: OutputChunk) {
  return {
    id: chunk.id,
    offset: chunk.offset || 0,
    bytes: Uint8Array.from(globalThis.atob(chunk.data), (character) => character.charCodeAt(0)),
  };
}

// Keep a bounded tail and reading window. Once the reading window is full,
// leave its anchor fixed and load subsequent persisted bytes on request.
export function appendOutputChunks(buffer: OutputBuffer, chunks: OutputChunk[]) {
  for (const chunk of chunks) {
    if (chunk.id <= buffer.after) {
      continue;
    }
    const decoded = decodeChunk(chunk);
    appendTerminalOutput(buffer, buffer.decoder.decode(decoded.bytes, { stream: true }));
    if (
      buffer.history &&
      !buffer.history.hasLater &&
      decoded.id > (buffer.history.chunks.at(-1)?.id || 0)
    ) {
      if (
        buffer.history.bytes + decoded.bytes.length > 1048576 ||
        buffer.history.chunks.length >= 4096
      ) {
        buffer.history.hasLater = true;
      } else {
        appendTerminalOutput(
          buffer.history,
          buffer.history.decoder.decode(decoded.bytes, { stream: true }),
          Infinity,
        );
        buffer.history.chunks.push(decoded);
        buffer.history.bytes += decoded.bytes.length;
      }
    }
    buffer.chunks.push(decoded);
    buffer.bytes += decoded.bytes.length;
    buffer.after = chunk.id;
  }
  while ((buffer.bytes > 262144 || buffer.chunks.length > 4096) && buffer.chunks.length) {
    const oldest = buffer.chunks[0];
    const remove =
      buffer.chunks.length > 4096
        ? oldest.bytes.length
        : Math.min(oldest.bytes.length, buffer.bytes - 262144);
    buffer.bytes -= remove;
    if (remove === oldest.bytes.length) {
      buffer.chunks.shift();
    } else {
      buffer.chunks[0] = {
        ...oldest,
        offset: oldest.offset + remove,
        bytes: oldest.bytes.slice(remove),
      };
    }
    buffer.hasEarlier = true;
  }
}

function renderChunks(chunks: DecodedChunk[]) {
  const state = { text: '', cursor: 0, escape: '', decoder: new globalThis.TextDecoder() };
  for (const chunk of chunks) {
    appendTerminalOutput(state, state.decoder.decode(chunk.bytes, { stream: true }), Infinity);
  }
  return state;
}

export function expandOutputHistory(buffer: OutputBuffer) {
  if (!buffer.history) {
    buffer.history = {
      chunks: [...buffer.chunks],
      hasEarlier: buffer.hasEarlier,
      hasLater: false,
      bytes: buffer.bytes,
      ...renderChunks(buffer.chunks),
    };
  }
  return buffer.history;
}

export function historyCursor(buffer: OutputBuffer) {
  const first = (buffer.history?.chunks || buffer.chunks)[0];
  return first ? { before: first.id, offset: first.offset } : null;
}

export function prependOutputPage(
  buffer: OutputBuffer,
  page: OutputPage,
  beforeTrim: (text: string) => void = () => {},
) {
  const history = expandOutputHistory(buffer);
  const older = page.chunks.map(decodeChunk);
  const current = history.chunks;
  if (older.length && current.length && older.at(-1)!.id === current[0].id) {
    // A page boundary may split a single database chunk. Join its byte slices
    // before decoding, so split UTF-8 and terminal escapes remain intact.
    const prefix = older.pop()!;
    const suffix = current[0];
    if (prefix.offset + prefix.bytes.length !== suffix.offset) {
      throw new Error('History page does not match its cursor. Scroll up to retry.');
    }
    const joined = new Uint8Array(prefix.bytes.length + suffix.bytes.length);
    joined.set(prefix.bytes);
    joined.set(suffix.bytes, prefix.bytes.length);
    older.push({ id: prefix.id, offset: prefix.offset, bytes: joined });
    history.chunks = [...older, ...current.slice(1)];
  } else {
    if (older.length && current.length && older.at(-1)!.id >= current[0].id) {
      throw new Error('History page overlaps the displayed output. Scroll up to retry.');
    }
    history.chunks = [...older, ...current];
  }
  history.hasEarlier = !!page.has_more;
  const rendered = renderChunks(history.chunks);
  beforeTrim(rendered.text);
  trimHistory(buffer, false);
  return history.text;
}

// Drop only the side the reader is navigating away from. The server remains the
// source for both directions; no retained execution bytes are deleted here.
function trimHistory(buffer: OutputBuffer, forward: boolean) {
  const history = buffer.history!;
  history.bytes = history.chunks.reduce((total, chunk) => total + chunk.bytes.length, 0);
  while (history.bytes > 1048576 || history.chunks.length > 4096) {
    const removed = forward ? history.chunks.shift()! : history.chunks.pop()!;
    history.bytes -= removed.bytes.length;
    if (forward) {
      history.hasEarlier = true;
    } else {
      history.hasLater = true;
    }
  }
  Object.assign(history, renderChunks(history.chunks));
}

export function appendHistoryPage(
  buffer: OutputBuffer,
  page: OutputPage,
  beforeTrim: (text: string) => void = () => {},
) {
  const history = buffer.history!;
  const last = history.chunks.at(-1)?.id || 0;
  const incoming = page.chunks.map(decodeChunk);
  let previous = last;
  for (const chunk of incoming) {
    if (chunk.id <= previous) {
      throw new Error('History page overlaps the displayed output. Scroll down to retry.');
    }
    previous = chunk.id;
  }
  history.chunks.push(...incoming);
  history.hasLater = previous < buffer.after;
  beforeTrim(renderChunks(history.chunks).text);
  trimHistory(buffer, true);
  return history.text;
}

// Keep metadata for every visited host, and at most eight loaded windows. An
// evicted reading window is reconstructed from immutable byte cursors on return.
export function releaseInactiveOutput(buffers: Map<string, OutputBuffer>, selected: OutputBuffer) {
  let remaining = 7;
  for (const buffer of [...buffers.values()].reverse()) {
    if (buffer === selected || !buffer.loaded) {
      continue;
    }
    if (remaining-- > 0) {
      continue;
    }
    const first = buffer.history?.chunks[0];
    const last = buffer.history?.chunks.at(-1);
    if (first && last) {
      buffer.bookmark = {
        first: first.id,
        firstOffset: first.offset,
        before: last.id,
        offset: last.offset + last.bytes.length,
        hasEarlier: buffer.history!.hasEarlier,
      };
    }
    buffer.text = '';
    buffer.escape = '';
    buffer.cursor = 0;
    buffer.chunks = [];
    buffer.bytes = 0;
    buffer.after = 0;
    buffer.loaded = false;
    buffer.complete = false;
    buffer.history = null;
    buffer.decoder = new globalThis.TextDecoder();
  }
}

async function restoreOutputHistory(
  buffer: OutputBuffer,
  path: `/runs/${string}/hosts/${string}/output`,
  request: APIClient,
  signal: AbortSignal,
) {
  const bookmark = buffer.bookmark;
  if (!bookmark) {
    return;
  }
  const restored = createOutputBuffer();
  let before = bookmark.before;
  let offset = bookmark.offset;
  for (let page = 0; page < 5; page++) {
    const result = await request(`${path}?before=${before}&offset=${offset}`, { signal });
    if (signal.aborted) {
      return;
    }
    if (!result.chunks.length) {
      throw new Error('Saved output is no longer available. Jump to latest to continue.');
    }
    prependOutputPage(restored, result);
    const history = restored.history!;
    const first = history.chunks[0];
    if (
      first.id < bookmark.first ||
      (first.id === bookmark.first && first.offset <= bookmark.firstOffset)
    ) {
      history.chunks = history.chunks.filter((chunk) => chunk.id >= bookmark.first);
      const start = history.chunks[0];
      if (!start || start.id !== bookmark.first || start.offset > bookmark.firstOffset) {
        throw new Error('Saved output is no longer available. Jump to latest to continue.');
      }
      const skip = bookmark.firstOffset - start.offset;
      history.chunks[0] = {
        ...start,
        offset: bookmark.firstOffset,
        bytes: start.bytes.slice(skip),
      };
      history.hasEarlier = bookmark.hasEarlier;
      history.hasLater = bookmark.before < buffer.after;
      trimHistory(restored, false);
      buffer.history = history;
      delete buffer.bookmark;
      return;
    }
    if (first.id > before || (first.id === before && first.offset >= offset)) {
      throw new Error('History cursor did not advance. Jump to latest to continue.');
    }
    before = first.id;
    offset = first.offset;
  }
  throw new Error('Saved output exceeded its reading window. Jump to latest to continue.');
}
