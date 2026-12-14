import assert from 'node:assert/strict';
import { lstat, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { setTimeout as delay } from 'node:timers/promises';
import { test } from 'vitest';
import { normalizeCoverage, runCommand, runLocal } from '../../scripts/local-verification.js';
import { hash } from '../../scripts/local-workspace.js';

const root = path.resolve('..');

async function fixture() {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-local-integration-'));
  const put = async (name, data) => {
    const file = path.join(directory, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, data);
  };
  await put('.gitignore', '.cache/\nnode_modules/\ndist/\nbin/\ntest-results/\n');
  await mkdir(path.join(directory, 'web/node_modules'), { recursive: true });
  await put(
    'web/package.json',
    JSON.stringify({
      scripts: {
        build: 'node worker.cjs assets production',
        'build:development': 'node worker.cjs assets development',
      },
    }),
  );
  await put(
    'Makefile',
    `
.PHONY: build-compile-production build-compile-development build-isolation-production build-isolation-development build-scan-production build-scan-development
build-compile-production build-compile-development build-isolation-production build-isolation-development build-scan-production build-scan-development:
\tnode web/worker.cjs $@
test-development:
\tnode web/worker.cjs $@
check-gosec check-test-contracts:
\tnode web/worker.cjs $@
coverage-production coverage-development coverage-frontend coverage-databases:
\tnode web/worker.cjs $@ "$(DATABASE_COVERAGE_IMAGES)"
coverage-merge coverage:
\tnode web/worker.cjs merge
`,
  );
  await put(
    'web/worker.cjs',
    `
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const cwd = process.cwd().endsWith('/web') ? path.resolve('..') : process.cwd();
const put = (file, value) => { if(process.env.LOCAL_TEST_MISSING_REPORT && file.endsWith(process.env.LOCAL_TEST_MISSING_REPORT)) return; const target = path.join(cwd, file); fs.mkdirSync(path.dirname(target), {recursive:true}); fs.writeFileSync(target,value); };
const args = process.argv.slice(2); const task = args[0];
assert.equal(process.env.LOCAL_PARALLEL, '0');
assert.equal(process.env.MAKEFLAGS?.includes('LOCAL_PARALLEL=1') || false, false);
const profile = task.endsWith('development') ? 'development' : 'production';
const binary = profile === 'production' ? 'piped' : 'piped-dev';
if (task === 'assets') { put('web/dist/index.html', args[1]); }
else if (task.startsWith('build-compile')) {
  assert.equal(fs.readFileSync(path.join(cwd,'web/dist/index.html'),'utf8'), profile);
  put('bin/' + binary, profile); fs.chmodSync(path.join(cwd,'bin',binary),0o755);
} else if (task.startsWith('build-isolation') || task.startsWith('build-scan')) {
  assert.equal(fs.readFileSync(path.join(cwd,'bin',binary),'utf8'), profile);
  if (process.env.LOCAL_TEST_FAIL_SCAN === 'true' && task === 'build-scan-development') { process.exit(7); }
} else if (task === 'test-development') {
  console.log('Checking CI assets for development tests');
  assert.equal(fs.readFileSync(path.join(cwd,'web/dist/index.html'),'utf8'), 'production', 'development tests must use the same production frontend as CI');
} else if (task === 'check-gosec') {
  for(const profile of ['production','development','wasi']) { put('test-results/gosec-' + profile + '.json', JSON.stringify({profile,issues:[]})); }
} else if (task === 'check-test-contracts') {
  put('test-results/test-contracts.json', JSON.stringify([{baseline_passed:true,fault_rejected:true}]));
} else if (task === 'coverage-production' || task === 'coverage-development') {
  for (const name of ['go','sdk-wasi','recovery-dependencies','store-catalog']) { put('test-results/coverage/' + name + '-' + profile + '.out', 'mode: set\\npiped/current.go:1.1,1.2 1 1\\n'); }
  put('test-results/coverage/go-' + profile + '.txt', 'function summary ' + profile);
} else if (task === 'coverage-frontend') {
  const file = path.join(cwd,'web/src/current.js');
  put('test-results/coverage/web/coverage-final.json',JSON.stringify({[file]:{path:file,statementMap:{},s:{}}}));
  put('test-results/coverage/web/coverage-summary.json',JSON.stringify({total:{lines:{total:1,covered:1}},[file]:{lines:{total:1,covered:1}}}));
  put('test-results/coverage/web/index.html','html report');
  put('test-results/coverage/web/lcov.info','SF:src/current.js\\n');
} else if (task === 'coverage-databases') {
  const image = args[1]; const name = image.replace(':','-');
  for (const p of ['production','development']) { put('test-results/coverage/databases/' + name + '-' + p + '.out','mode: set\\npiped/current.go:1.1,1.2 1 1\\n'); }
  put('test-results/coverage/databases/' + name + '.json',JSON.stringify([{image,result:'passed',database_packages_only:true,version:'fixture',digest:image.split(':')[0]+'@sha256:'+'a'.repeat(64)}]));
} else if (task === 'merge') {
  if (process.env.LOCAL_TEST_FAIL_MERGE === 'true') { process.exit(8); }
  put('test-results/coverage/go-all.out','merged');
} else { throw new Error('Unknown fixture task: ' + task); }
`,
  );
  await put(
    'web/scripts/check-coverage.mjs',
    `import assert from 'node:assert/strict'; import fs from 'node:fs'; import path from 'node:path'; const report=JSON.parse(fs.readFileSync('test-results/coverage/web/coverage-final.json','utf8')); assert.ok(Object.hasOwn(report,path.resolve('web/src/current.js')));`,
  );
  await put('web/src/current.js', 'export const value = 1;\n');
  return {
    directory,
    put,
    cleanup: async () => {
      await rm(directory, { recursive: true, force: true });
      const namespace = path.join(
        os.tmpdir(),
        `piped-local-${process.getuid()}-${hash(directory).slice(0, 16)}`,
      );
      await rm(namespace, { recursive: true, force: true });
    },
  };
}

const options = { event: () => {} };

test('the runner builds both profiles in isolated workspaces, preserves current uncommitted inputs and promotes only checked executables', async () => {
  const f = await fixture();
  try {
    const result = await runLocal(f.directory, ['build', 'build-dev'], '2', options);
    assert.equal(result.status, 'passed');
    assert.equal(await readFile(path.join(f.directory, 'bin/piped'), 'utf8'), 'production');
    assert.equal(await readFile(path.join(f.directory, 'bin/piped-dev'), 'utf8'), 'development');
    assert.ok((await lstat(path.join(f.directory, 'bin/piped'))).mode & 0o111);
    assert.equal(
      await readFile(path.join(f.directory, 'web/dist/index.html'), 'utf8'),
      'development',
    );
    assert.ok(Object.values(result.jobs).every((item) => item.ok));
    const report = JSON.parse(
      await readFile(path.join(f.directory, 'test-results/local/last/verification.json'), 'utf8'),
    );
    assert.equal(Object.keys(report.jobs).length, 8);
    assert.equal(report.snapshot.length, 40);
    // Consecutive invocations replace a bounded report, without stale build outputs.
    await runLocal(f.directory, ['build'], '1', options);
    assert.equal(
      await readFile(path.join(f.directory, 'web/dist/index.html'), 'utf8'),
      'production',
    );
    assert.deepEqual(await readdir(path.join(f.directory, 'test-results/local')), ['last']);
    await runLocal(f.directory, ['build-dev']);
    assert.equal(
      await readFile(path.join(f.directory, 'web/dist/index.html'), 'utf8'),
      'development',
    );
  } finally {
    await f.cleanup();
  }
}, 30000);

test('failed scans, changed source and binary tampering all reject output promotion and retain the failure report', async () => {
  for (const mode of ['scan', 'source', 'binary']) {
    const f = await fixture();
    try {
      await f.put('bin/piped', 'old verified binary');
      if (mode === 'scan') {
        process.env.LOCAL_TEST_FAIL_SCAN = 'true';
      }
      let changed = false;
      const failure = runLocal(
        f.directory,
        mode === 'scan' ? ['build', 'build-dev'] : ['build'],
        '1',
        {
          event: (kind, job) => {
            if (mode === 'binary' && kind === 'passed' && job.id === 'build-scan-production') {
              const active = path.join(
                os.tmpdir(),
                `piped-local-${process.getuid()}-${hash(f.directory).slice(0, 16)}`,
                'active/source/bin/piped',
              );
              process
                .getBuiltinModule('node:fs')
                .writeFileSync(active, 'tampered after all checks');
            }
            if (mode === 'source' && !changed && kind === 'started') {
              changed = true;
              // Synchronous source edit simulates an editor save while the snapshot builds.
              process
                .getBuiltinModule('node:fs')
                .writeFileSync(path.join(f.directory, 'web/src/current.js'), 'changed source');
            }
          },
        },
      );
      await assert.rejects(failure);
      assert.equal(
        await readFile(path.join(f.directory, 'bin/piped'), 'utf8'),
        'old verified binary',
      );
      const report = JSON.parse(
        await readFile(path.join(f.directory, 'test-results/local/last/verification.json'), 'utf8'),
      );
      assert.equal(report.status, 'failed');
      if (mode === 'binary') {
        assert.ok(
          Object.values(report.jobs).every((job) => job.ok),
          'tampering must happen after both real checks passed',
        );
      }
      assert.match(
        report.error,
        mode === 'source'
          ? /Checkout source changed/
          : mode === 'binary'
            ? /Binary changed/
            : /Local verification failed/,
      );
    } finally {
      delete process.env.LOCAL_TEST_FAIL_SCAN;
      await f.cleanup();
    }
  }
}, 30000);

test('full and partial coverage require their producers, merge checks and inventory before promoting paths and complete local reports', async () => {
  for (const goal of ['coverage-all', 'coverage']) {
    const f = await fixture();
    try {
      const result = await runLocal(f.directory, [goal], '2', options);
      const coverage = path.join(f.directory, 'test-results/coverage');
      assert.equal(result.status, 'passed');
      assert.equal(await readFile(path.join(coverage, 'go-all.out'), 'utf8'), 'merged');
      for (const profile of ['production', 'development']) {
        assert.equal(
          await readFile(path.join(coverage, 'go-' + profile + '.txt'), 'utf8'),
          'function summary ' + profile,
        );
      }
      assert.equal(await readFile(path.join(coverage, 'web/index.html'), 'utf8'), 'html report');
      assert.equal(
        await readFile(path.join(coverage, 'web/lcov.info'), 'utf8'),
        'SF:src/current.js\n',
      );
      const report = JSON.parse(
        await readFile(path.join(coverage, 'web/coverage-final.json'), 'utf8'),
      );
      const name = path.join(f.directory, 'web/src/current.js');
      assert.equal(report[name].path, name);
      const summary = JSON.parse(
        await readFile(path.join(coverage, 'web/coverage-summary.json'), 'utf8'),
      );
      assert.equal(summary.total.lines.covered, 1);
      assert.ok(summary[name]);
      assert.equal(Object.keys(result.jobs).length, goal === 'coverage-all' ? 7 : 4);
      process.env.LOCAL_TEST_FAIL_MERGE = 'true';
      await assert.rejects(runLocal(f.directory, [goal], '2', options), /coverage did not pass/);
      assert.equal(await readFile(path.join(coverage, 'go-all.out'), 'utf8'), 'merged');
      for (const profile of ['production', 'development']) {
        assert.equal(
          await readFile(path.join(coverage, 'go-' + profile + '.txt'), 'utf8'),
          'function summary ' + profile,
        );
      }
    } finally {
      delete process.env.LOCAL_TEST_FAIL_MERGE;
      await f.cleanup();
    }
  }
}, 60000);

test('coverage path normalization preserves every record and rejects paths outside the checked source', () => {
  assert.deepEqual(
    normalizeCoverage(
      {
        total: { lines: 1 },
        '/snapshot/web/a.js': { path: '/snapshot/web/a.js', s: { 1: 2 } },
        '/snapshot/web/b.js': { lines: 3 },
      },
      '/snapshot',
      '/checkout',
    ),
    {
      total: { lines: 1 },
      '/checkout/web/a.js': { path: '/checkout/web/a.js', s: { 1: 2 } },
      '/checkout/web/b.js': { lines: 3 },
    },
  );
  for (const name of ['/elsewhere/a.js', '/snapshot', '/snapshot/../escape.js']) {
    assert.throws(() => normalizeCoverage({ [name]: {} }, '/snapshot', '/checkout'), /escaped/);
  }
});

test('command execution fails closed, bounds retained logs and strips inherited Make recursion overrides', async () => {
  const result = await runCommand(
    [process.execPath, '-e', `process.stdout.write('x'.repeat(2*1024*1024)+'tail');`],
    root,
  );
  assert.equal(result.ok, true);
  assert.equal(result.output.length, 1024 * 1024);
  assert.equal(result.output.subarray(-4).toString(), 'tail');
  assert.equal(result.truncated, true);
  const missing = await runCommand(['/does/not/exist'], root);
  assert.equal(missing.ok, false);
  assert.match(missing.error, /ENOENT/);
  const failed = await runCommand([process.execPath, '-e', 'process.exit(7)'], root);
  assert.equal(failed.code, 7);
  assert.equal(failed.ok, false);
  const stripped = await runCommand(
    [
      process.execPath,
      '-e',
      `const assert=require('node:assert/strict');assert.equal(process.env.LOCAL_PARALLEL,'0');for(const key of ['MAKEFLAGS','MFLAGS','MAKELEVEL','MAKEOVERRIDES','GNUMAKEFLAGS'])assert.equal(process.env[key],undefined);`,
    ],
    root,
    undefined,
    {
      LOCAL_PARALLEL: '1',
      MAKEFLAGS: 'LOCAL_PARALLEL=1',
      MFLAGS: '-j20',
      MAKELEVEL: '9',
      MAKEOVERRIDES: 'LOCAL_PARALLEL=1',
      GNUMAKEFLAGS: '-j20',
    },
  );
  assert.equal(stripped.ok, true, stripped.output.toString());
});

test('cancellation waits for process-group cleanup and never accepts a zero-exit cancelled child', async () => {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-local-cancel-'));
  try {
    const ready = path.join(directory, 'ready');
    const done = path.join(directory, 'done');
    const controller = new AbortController();
    const running = runCommand(
      [
        process.execPath,
        '-e',
        `const fs=require('node:fs');process.on('SIGTERM',()=>{fs.writeFileSync(${JSON.stringify(done)},'cleaned');process.exit(0);});fs.writeFileSync(${JSON.stringify(ready)},'ready');setInterval(()=>{},1000);`,
      ],
      directory,
      controller.signal,
    );
    for (let tries = 0; tries < 200; tries++) {
      try {
        await lstat(ready);
        break;
      } catch (error) {
        assert.equal(error.code, 'ENOENT');
        await delay(5);
      }
    }
    assert.ok(await lstat(ready));
    controller.abort();
    assert.equal((await running).ok, false);
    assert.equal(await readFile(done, 'utf8'), 'cleaned');
    const aborted = globalThis.AbortSignal.abort();
    const forbidden = path.join(directory, 'cancelled-command');
    assert.equal(
      (
        await runCommand(
          [
            process.execPath,
            '-e',
            `require('node:fs').writeFileSync(${JSON.stringify(forbidden)}, 'started');`,
          ],
          directory,
          aborted,
        )
      ).ok,
      false,
    );
    await assert.rejects(lstat(forbidden), /ENOENT/);
  } finally {
    await rm(directory, { recursive: true });
  }
});

test('successful local checks retain scanner and mutation evidence at their existing paths and in the latest report', async () => {
  const f = await fixture();
  try {
    const result = await runLocal(
      f.directory,
      ['check-gosec', 'check-test-contracts'],
      '1',
      options,
    );
    const expected = [
      'gosec-production.json',
      'gosec-development.json',
      'gosec-wasi.json',
      'test-contracts.json',
    ];
    assert.deepEqual(
      result.jobs.static.reports.map((file) => file.name),
      expected,
    );
    for (const name of expected) {
      const legacy = await readFile(path.join(f.directory, 'test-results', name), 'utf8');
      const retained = await readFile(
        path.join(f.directory, 'test-results/local/last/artifacts/static', name),
        'utf8',
      );
      assert.equal(legacy, retained);
      assert.doesNotThrow(() => JSON.parse(retained));
    }
    await f.put('test-results/gosec-wasi.json', 'previous verified report');
    process.env.LOCAL_TEST_MISSING_REPORT = 'gosec-wasi.json';
    await assert.rejects(
      runLocal(f.directory, ['check-gosec'], '1', options),
      /Local verification failed/,
    );
    assert.equal(
      await readFile(path.join(f.directory, 'test-results/gosec-wasi.json'), 'utf8'),
      'previous verified report',
    );
    const failed = JSON.parse(
      await readFile(path.join(f.directory, 'test-results/local/last/verification.json'), 'utf8'),
    );
    assert.equal(failed.jobs.static.ok, false);
    assert.match(failed.jobs.static.error, /ENOENT/);
    assert.ok(
      await lstat(
        path.join(f.directory, 'test-results/local/last/artifacts/static/gosec-production.json'),
      ),
    );
  } finally {
    delete process.env.LOCAL_TEST_MISSING_REPORT;
    await f.cleanup();
  }
}, 30000);

test.each([{ goals: ['test-development'] }, { goals: ['test-development', 'build-dev'] }])(
  'development tests keep CI production assets for $goals',
  async ({ goals }) => {
    const f = await fixture();
    try {
      let result;
      try {
        result = await runLocal(f.directory, goals, '2', options);
      } catch (error) {
        const log = await readFile(
          path.join(f.directory, 'test-results/local/last/development.log'),
          'utf8',
        );
        throw new Error(log, { cause: error });
      }
      assert.match(
        await readFile(path.join(f.directory, 'test-results/local/last/development.log'), 'utf8'),
        /Checking CI assets for development tests/,
      );
      assert.equal(result.status, 'passed');
      assert.equal(result.jobs.development.ok, true);
      if (goals.includes('build-dev')) {
        assert.equal(result.jobs['build-isolation-development'].ok, true);
        assert.equal(
          await readFile(path.join(f.directory, 'bin/piped-dev'), 'utf8'),
          'development',
        );
      }
    } finally {
      await f.cleanup();
    }
  },
  30000,
);
