import assert from 'node:assert/strict';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { spawnSync } from 'node:child_process';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { runInNewContext } from 'node:vm';
import { test } from 'vitest';

const buildScript = await readFile(path.resolve('scripts/build-plugin-runtime.mjs'), 'utf8');
const buildProgram = buildScript.replace(/^import .*;\n/gm, '');
const entry = (code) => [
  {
    output: [
      { type: 'asset', source: 'ignored' },
      { type: 'chunk', isEntry: true, code },
    ],
  },
];

test('portable view builds are standalone IIFEs with production Vue definitions and no Node runtime globals', async () => {
  const calls = [];
  await runInNewContext(`(async () => {${buildProgram}})()`, {
    assert,
    build: async (options) => {
      calls.push(options);
      return entry(calls.length === 1 ? '/* isolated worker */' : '/* trusted renderer */');
    },
  });
  assert.equal(calls.length, 2);
  assert.equal(calls[0].configFile, false);
  assert.equal(calls[0].build.write, false);
  assert.equal(calls[0].build.lib.entry, 'src/features/plugins/remote-view-worker-entry.ts');
  assert.equal(calls[0].build.lib.name, 'PipedPluginWorker');
  assert.equal(calls[0].build.lib.formats.join(','), 'iife');
  assert.equal(calls[0].define['process.env.NODE_ENV'], '"production"');
  assert.equal(calls[0].define.__VUE_PROD_DEVTOOLS__, false);
  assert.equal(calls[1].configFile, false);
  assert.equal(calls[1].build.emptyOutDir, false);
  assert.equal(calls[1].build.lib.entry, 'src/features/plugins/remote-view-runtime.ts');
  assert.equal(calls[1].build.lib.name, 'PipedPluginView');
  assert.equal(calls[1].build.lib.formats.join(','), 'iife');
  assert.equal(calls[1].build.lib.fileName(), 'plugin-runtime.js');
  assert.equal(JSON.parse(calls[1].define.__PIPED_PLUGIN_WORKER__), '/* isolated worker */');
});

test('missing entries, malformed build results and HTML script terminators reject publication', async () => {
  for (const [worker, renderer] of [
    [null, entry('safe')],
    [[], entry('safe')],
    [[{}], entry('safe')],
    [[{ output: [] }], entry('safe')],
    [entry('worker'), null],
    [entry('worker'), []],
    [entry('worker'), [{}]],
    [entry('worker'), [{ output: [] }]],
    [entry('worker'), entry('unexpected </ScRiPt> markup')],
  ]) {
    let count = 0;
    await assert.rejects(
      runInNewContext(`(async () => {${buildProgram}})()`, {
        assert,
        build: async () => (++count === 1 ? worker : renderer),
      }),
    );
  }
});

test('artifact isolation checks also inspect the separately embedded plugin runtime', async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-runtime-artifact-'));
  t.onTestFinished(() => rm(root, { recursive: true, force: true }));
  await mkdir(path.join(root, 'scripts'));
  await mkdir(path.join(root, 'dist', 'assets'), { recursive: true });
  await writeFile(
    path.join(root, 'scripts', 'check-build.mjs'),
    await readFile(path.resolve('scripts/check-build.mjs')),
  );
  await writeFile(path.join(root, 'dist', 'assets', 'app.js'), '/* production application */');
  const command = (args = []) =>
    spawnSync(process.execPath, [path.join(root, 'scripts', 'check-build.mjs'), ...args], {
      encoding: 'utf8',
    });
  for (const marker of [
    'process.env.NODE_ENV',
    '/development/keys',
    '__coverage__',
    'piped_open_credential_form',
  ]) {
    await writeFile(path.join(root, 'dist', 'plugin-runtime.js'), marker);
    assert.notEqual(command().status, 0, marker);
  }
  await writeFile(path.join(root, 'dist', 'plugin-runtime.js'), '/* portable isolated renderer */');
  assert.equal(command().status, 0);
  assert.notEqual(command(['--development']).status, 0);
  await writeFile(
    path.join(root, 'dist', 'assets', 'app.js'),
    'piped_list_users piped_open_credential_form',
  );
  assert.equal(command(['--development']).status, 0);
});
