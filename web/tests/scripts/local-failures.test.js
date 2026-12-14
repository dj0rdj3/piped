import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { setTimeout as delay } from 'node:timers/promises';
import { test, vi } from 'vitest';
import { hash, linkRuntime, publicSource } from '../../scripts/local-workspace.js';
import { runCommand } from '../../scripts/local-verification.js';

async function withFaults(factory, run) {
  vi.resetModules();
  const real = await vi.importActual('node:fs/promises');
  vi.doMock('node:fs/promises', () => ({ ...real, ...factory(real) }));
  try {
    await run(
      await import('../../scripts/local-workspace.js'),
      await import('../../scripts/local-verification.js'),
      await import('../../scripts/local-reports.js'),
    );
  } finally {
    vi.doUnmock('node:fs/promises');
    vi.resetModules();
  }
}
const ioFailure = () => Object.assign(new Error('injected storage failure'), { code: 'EIO' });

test('source and runtime-link I/O failures propagate instead of silently omitting build inputs', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-io-'));
  try {
    await writeFile(path.join(root, 'not-directory'), 'input');
    await assert.rejects(publicSource(path.join(root, 'not-directory')), /ENOTDIR/);
    await assert.rejects(linkRuntime(root, path.join(root, 'missing/child')), /ENOENT/);
  } finally {
    await rm(root, { recursive: true });
  }
});

test('a failed owner-record write removes the incomplete lock and permits the next run', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-owner-'));
  const base = path.join(os.tmpdir(), `piped-local-${process.getuid()}-${hash(root).slice(0, 16)}`);
  try {
    let reached = false;
    await withFaults(
      (real) => ({
        writeFile: async (file, ...args) => {
          if (file === path.join(base, 'active/owner.json')) {
            reached = true;
            throw ioFailure();
          }
          return real.writeFile(file, ...args);
        },
      }),
      async ({ acquireWorkspace }) => {
        await assert.rejects(acquireWorkspace(root), /injected storage failure/);
        assert.equal(reached, true);
        assert.deepEqual(await readdir(base), []);
      },
    );
    await withFaults(
      (real) => ({
        mkdir: async (file, ...args) => {
          if (file === path.join(base, 'active')) {
            throw ioFailure();
          }
          return real.mkdir(file, ...args);
        },
      }),
      async ({ acquireWorkspace }) => {
        await assert.rejects(acquireWorkspace(root), /injected storage failure/);
        assert.deepEqual(await readdir(base), []);
      },
    );
    const { acquireWorkspace } = await import('../../scripts/local-workspace.js');
    assert.equal(await acquireWorkspace(root), path.join(base, 'active'));
  } finally {
    await rm(base, { recursive: true, force: true });
    await rm(root, { recursive: true });
  }
});

test('directory promotion restores previous reports after rename failure, and cleans staging after backup allocation failure', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-promote-'));
  const source = path.join(root, 'new');
  const target = path.join(root, 'old');
  try {
    await mkdir(source);
    await mkdir(target);
    await writeFile(path.join(source, 'result'), 'replacement');
    await writeFile(path.join(target, 'result'), 'previous');
    for (const [stage, existing] of [
      ['promote', true],
      ['promote', false],
      ['backup', true],
    ]) {
      await rm(target, { recursive: true, force: true });
      if (existing) {
        await mkdir(target);
        await writeFile(path.join(target, 'result'), 'previous');
      }
      let reached = false;
      await withFaults(
        (real) =>
          stage === 'promote'
            ? {
                rename: async (from, to) => {
                  if (from.startsWith(target + '.local-new-') && to === target) {
                    reached = true;
                    throw ioFailure();
                  }
                  return real.rename(from, to);
                },
              }
            : {
                mkdtemp: async (prefix, ...args) => {
                  if (prefix.startsWith(target + '.local-old-')) {
                    reached = true;
                    throw ioFailure();
                  }
                  return real.mkdtemp(prefix, ...args);
                },
              },
        async ({ replaceTree }) => {
          await assert.rejects(replaceTree(source, target), /injected storage failure/);
          assert.equal(reached, true);
          if (existing) {
            assert.equal(await readFile(path.join(target, 'result'), 'utf8'), 'previous');
          } else {
            await assert.rejects(readFile(path.join(target, 'result')), /ENOENT/);
          }
          assert.deepEqual((await readdir(root)).sort(), existing ? ['new', 'old'] : ['new']);
        },
      );
    }
  } finally {
    await rm(root, { recursive: true });
  }
});

test('an unexpected scratch-volume error fails the run, retains diagnostics and releases its workspace', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-scratch-'));
  const base = path.join(os.tmpdir(), `piped-local-${process.getuid()}-${hash(root).slice(0, 16)}`);
  const previous = process.env.PIPED_TEST_FILE_STREAM_DIRECTORY;
  delete process.env.PIPED_TEST_FILE_STREAM_DIRECTORY;
  try {
    await mkdir(path.join(root, 'web/node_modules'), { recursive: true });
    await writeFile(path.join(root, 'Makefile'), 'all:\n\ttrue\n');
    let reached = false;
    await withFaults(
      () => ({
        statfs: async () => {
          reached = true;
          throw ioFailure();
        },
      }),
      async (_workspace, { runLocal }) => {
        await assert.rejects(runLocal(root, ['build']), /injected storage failure/);
        assert.equal(reached, true);
        assert.deepEqual(await readdir(base), []);
        const result = JSON.parse(
          await readFile(path.join(root, 'test-results/local/last/verification.json'), 'utf8'),
        );
        assert.equal(result.status, 'failed');
      },
    );
  } finally {
    if (previous === undefined) {
      delete process.env.PIPED_TEST_FILE_STREAM_DIRECTORY;
    } else {
      process.env.PIPED_TEST_FILE_STREAM_DIRECTORY = previous;
    }
    await rm(base, { recursive: true, force: true });
    await rm(root, { recursive: true });
  }
});

test('stubborn process groups receive the bounded forceful stop, and signal errors fail closed', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-kill-'));
  const originalKill = process.kill.bind(process);
  try {
    for (const refuse of [false, true]) {
      const ready = path.join(root, refuse ? 'refuse' : 'ready');
      const abort = new AbortController();
      const signals = [];
      const kill = vi.spyOn(process, 'kill').mockImplementation((pid, signal) => {
        signals.push(signal);
        if (refuse && signal === 'SIGTERM') {
          throw Object.assign(new Error('injected signal failure'), { code: 'EPERM' });
        }
        return originalKill(pid, signal);
      });
      vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
      try {
        const running = runCommand(
          [
            process.execPath,
            '-e',
            `require('node:fs').writeFileSync(${JSON.stringify(ready)},'ready');process.on('SIGTERM',()=>{});setInterval(()=>{},1000);`,
          ],
          root,
          abort.signal,
        );
        for (let tries = 0; tries < 200; tries++) {
          try {
            await readFile(ready);
            break;
          } catch (error) {
            assert.equal(error.code, 'ENOENT');
            await delay(5);
          }
        }
        assert.equal(await readFile(ready, 'utf8'), 'ready');
        abort.abort();
        await vi.advanceTimersByTimeAsync(30000);
        const result = await running;
        assert.equal(result.ok, false);
        assert.deepEqual(signals, ['SIGTERM', 'SIGKILL']);
        if (refuse) {
          assert.match(result.error, /injected signal failure/);
        }
      } finally {
        vi.useRealTimers();
        kill.mockRestore();
      }
    }
  } finally {
    await rm(root, { recursive: true });
  }
});

test('a report changing during capture fails instead of retaining a partial diagnostic', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-report-race-'));
  const input = path.join(root, 'worker/test-results/report.json');
  try {
    await mkdir(path.dirname(input), { recursive: true });
    await writeFile(input, 'complete report');
    let reached = false;
    await withFaults(
      (real) => ({
        lstat: async (file, ...args) => {
          const info = await real.lstat(file, ...args);
          if (file === input) {
            await real.truncate(file, 2);
            reached = true;
          }
          return info;
        },
      }),
      async (_workspace, _verification, { retainReports }) => {
        await assert.rejects(
          retainReports(
            path.join(root, 'worker'),
            path.join(root, 'reports'),
            'quality',
            ['report.json'],
            true,
          ),
          /changed while it was read/,
        );
        assert.equal(reached, true);
        assert.equal((await readFile(input)).length, 2);
      },
    );
  } finally {
    await rm(root, { recursive: true });
  }
});

test('an already cancelled command never reaches the operating-system spawn boundary', async () => {
  vi.resetModules();
  const real = await vi.importActual('node:child_process');
  const spawn = vi.fn(() => assert.fail('A cancelled command attempted to start a process.'));
  vi.doMock('node:child_process', () => ({ ...real, spawn }));
  try {
    const { runCommand } = await import('../../scripts/local-verification.js');
    const result = await runCommand(
      ['must-not-start'],
      os.tmpdir(),
      globalThis.AbortSignal.abort(),
    );
    assert.equal(result.ok, false);
    assert.equal(result.output.length, 0);
    assert.equal(spawn.mock.calls.length, 0);
  } finally {
    vi.doUnmock('node:child_process');
    vi.resetModules();
  }
});

test('a failed binary replacement preserves the existing executable and removes its staging files', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-binary-io-'));
  const source = path.join(root, 'compiled');
  const destination = path.join(root, 'binary');
  try {
    await writeFile(source, '#!/bin/sh\nexit 0\n', { mode: 0o755 });
    await writeFile(destination, 'previous executable');
    let reached = false;
    await withFaults(
      (real) => ({
        rename: async (from, to) => {
          if (to === destination && from.includes('.local-file-')) {
            reached = true;
            throw ioFailure();
          }
          return real.rename(from, to);
        },
      }),
      async ({ replaceBinary }) => {
        await assert.rejects(
          replaceBinary(source, destination, hash(await readFile(source))),
          /injected storage failure/,
        );
        assert.equal(reached, true);
        assert.equal(await readFile(destination, 'utf8'), 'previous executable');
        assert.deepEqual((await readdir(root)).sort(), ['binary', 'compiled']);
      },
    );
  } finally {
    await rm(root, { recursive: true });
  }
});

test('source inventory propagates an input read error instead of silently omitting that public file', async () => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-source-io-'));
  const input = path.join(root, 'Makefile');
  try {
    await writeFile(input, 'all:\n\ttrue\n');
    let reached = false;
    await withFaults(
      (real) => ({
        lstat: async (file, ...args) => {
          if (file === input) {
            reached = true;
            throw ioFailure();
          }
          return real.lstat(file, ...args);
        },
      }),
      async ({ publicSource }) => {
        await assert.rejects(publicSource(root), /injected storage failure/);
        assert.equal(reached, true);
      },
    );
  } finally {
    await rm(root, { recursive: true });
  }
});
