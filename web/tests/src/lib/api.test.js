import assert from 'node:assert/strict';
import { afterEach, test, vi } from 'vitest';
import { api, ApiError } from '../../../src/lib/api.ts';

const originalFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = originalFetch;
  vi.useRealTimers();
});

test('requests use same-origin cookies and the CSRF request header', async () => {
  globalThis.fetch = async (path, options) => {
    assert.equal(path, '/api/auth/login');
    assert.equal(options.credentials, 'same-origin');
    assert.equal(options.method, 'POST');
    assert.equal(options.headers['X-Piped-Request'], '1');
    assert.equal(options.headers['Content-Type'], 'application/json');
    assert.deepEqual(JSON.parse(options.body), { username: 'admin', password: 'secret' });
    return Response.json({ user: { id: 1 } });
  };
  assert.deepEqual(
    await api('/auth/login', { method: 'POST', body: { username: 'admin', password: 'secret' } }),
    { user: { id: 1 } },
  );
});

test('204 responses do not require a JSON body', async () => {
  globalThis.fetch = async () => new Response(null, { status: 204 });
  assert.equal(await api('/auth/logout', { method: 'POST' }), null);
});

for (const status of [200, 201]) {
  test(`a successful ${status} write with unreadable JSON cannot report a save`, async () => {
    globalThis.fetch = async () =>
      new Response('<html>private upstream details</html>', { status });
    await assert.rejects(
      api('/settings', { method: 'PUT', body: { terminal_font_size: 16 } }),
      (error) =>
        error instanceof ApiError &&
        error.status === status &&
        /response/i.test(error.message) &&
        error.code === 'invalid_response' &&
        /may have completed/.test(error.message) &&
        !error.message.includes('private upstream details'),
    );
  });
}

test('unreadable reads remain retryable without suggesting a write occurred', async () => {
  globalThis.fetch = async () => new Response('invalid JSON');
  await assert.rejects(
    api('/users'),
    (error) => error.code === 'invalid_response' && !/may have completed/.test(error.message),
  );
});

for (const status of [200, 401, 503]) {
  test(`cancelling a ${status} response body preserves cancellation`, async () => {
    const controller = new AbortController();
    const stream = new globalThis.ReadableStream({
      start(body) {
        controller.signal.addEventListener('abort', () => body.error(controller.signal.reason));
      },
    });
    globalThis.fetch = async () => new Response(stream, { status });
    const pending = api('/users', { signal: controller.signal });
    await Promise.resolve();
    controller.abort();
    await assert.rejects(pending, (error) => error.name === 'AbortError');
  });
}

test('request cancellation forwards its abort error to the bounded request', async () => {
  const controller = new AbortController();
  globalThis.fetch = async (_path, { signal }) => {
    assert.equal(signal.aborted, false);
    controller.abort();
    signal.throwIfAborted();
  };
  await assert.rejects(
    api('/users', { signal: controller.signal }),
    (err) => err.name === 'AbortError',
  );
});

test('an already cancelled request retains its cancellation reason', async () => {
  const controller = new AbortController();
  const reason = new Error('caller cancelled');
  controller.abort(reason);
  globalThis.fetch = async (_path, { signal }) => signal.throwIfAborted();
  await assert.rejects(api('/users', { signal: controller.signal }), (error) => error === reason);
});

for (const method of ['GET', 'POST']) {
  for (const stalled of ['headers', 'body']) {
    test(`${method} bounds stalled ${stalled} without replaying the request`, async () => {
      vi.useFakeTimers();
      let requests = 0;
      globalThis.fetch = async (_path, { signal }) => {
        requests++;
        if (stalled === 'headers') {
          return new Promise((_resolve, reject) => {
            signal.addEventListener('abort', () => reject(signal.reason), { once: true });
          });
        }
        return new Response(
          new globalThis.ReadableStream({
            start(body) {
              signal.addEventListener('abort', () => body.error(signal.reason), { once: true });
            },
          }),
          { status: 200 },
        );
      };
      const pending = api('/auth/login', { method });
      const rejected = assert.rejects(
        pending,
        (error) =>
          error instanceof ApiError &&
          error.code === 'request_timeout' &&
          error.status === 0 &&
          /timed out/.test(error.message) &&
          error.message.includes('may have completed') === (method === 'POST'),
      );
      await vi.advanceTimersByTimeAsync(19999);
      assert.equal(requests, 1);
      await vi.advanceTimersByTimeAsync(1);
      await rejected;
      assert.equal(requests, 1);
      assert.equal(vi.getTimerCount(), 0);
    });
  }
}

test('completed requests release their deadline and caller cancellation listener', async () => {
  vi.useFakeTimers();
  const controller = new AbortController();
  const remove = vi.spyOn(controller.signal, 'removeEventListener');
  globalThis.fetch = async () => Response.json({ users: [] });
  await api('/users', { signal: controller.signal });
  assert.equal(vi.getTimerCount(), 0);
  assert.equal(remove.mock.calls[0][0], 'abort');
});

test('failed writes report uncertainty without exposing network diagnostics', async () => {
  globalThis.fetch = async () => {
    throw new Error('private address and credentials');
  };
  await assert.rejects(
    api('/auth/logout', { method: 'POST' }),
    (error) =>
      error.code === 'connection_failed' &&
      /may have completed/.test(error.message) &&
      !/private address/.test(error.message),
  );
});

test('structured errors retain their HTTP status', async () => {
  globalThis.fetch = async () => Response.json({ error: 'Sign in required' }, { status: 401 });
  await assert.rejects(
    api('/auth/me'),
    (err) => err instanceof ApiError && err.status === 401 && err.message === 'Sign in required',
  );
});

test('host diagnostic codes are visible without accepting malformed proxy-supplied identifiers', async () => {
  for (const code of [
    'plugin_action_timeout',
    undefined,
    'private\nvalue',
    'valid\n',
    {},
    'a'.repeat(65),
  ]) {
    globalThis.fetch = async () =>
      Response.json({ error: 'Plugin stopped', code }, { status: 503 });
    await assert.rejects(api('/plugins/fixture/reports/sync'), (error) => {
      const valid = code === 'plugin_action_timeout';
      return (
        error.code === (valid ? code : 'http_error') &&
        error.message === (valid ? 'Plugin stopped (plugin_action_timeout)' : 'Plugin stopped')
      );
    });
  }
});

test('proxy errors and connection failures have useful messages', async () => {
  globalThis.fetch = async () => new Response('Bad Gateway', { status: 502 });
  await assert.rejects(
    api('/users'),
    (err) => err.status === 502 && err.message.includes('try again'),
  );
  globalThis.fetch = async () => {
    throw new TypeError('internal network details');
  };
  await assert.rejects(
    api('/users'),
    (err) =>
      err.status === 0 &&
      err.message.includes('Could not reach') &&
      !err.message.includes('internal network details'),
  );
});
