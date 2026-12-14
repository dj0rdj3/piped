import assert from 'node:assert/strict';
import path from 'node:path';
import process from 'node:process';
import { test, vi } from 'vitest';

test('the CLI forwards requested goals and cancellation, removes signal handlers, and propagates failures', async () => {
  const original = process.argv;
  for (const fails of [false, true]) {
    const counts = ['SIGINT', 'SIGTERM'].map((name) => process.listenerCount(name));
    const run = vi.fn(async (root, goals, jobs, { signal }) => {
      assert.equal(root, path.resolve('.'));
      assert.deepEqual(goals, ['build', 'coverage-all']);
      assert.equal(jobs, '2');
      assert.equal(signal.aborted, false);
      process.listeners('SIGINT').at(-1)();
      assert.equal(signal.aborted, true);
      if (fails) {
        throw new Error('failed verification');
      }
    });
    vi.resetModules();
    vi.doMock('../../scripts/local-verification.js', () => ({ runLocal: run }));
    process.argv = [original[0], 'local-verification-cli.mjs', '2', 'build', 'coverage-all'];
    try {
      const loaded = import('../../scripts/local-verification-cli.mjs');
      if (fails) {
        await assert.rejects(loaded, /failed verification/);
      } else {
        await loaded;
      }
      assert.equal(run.mock.calls.length, 1);
      assert.deepEqual(
        ['SIGINT', 'SIGTERM'].map((name) => process.listenerCount(name)),
        counts,
      );
    } finally {
      process.argv = original;
      vi.doUnmock('../../scripts/local-verification.js');
      vi.resetModules();
    }
  }
});
