import assert from 'node:assert/strict';
import { Buffer } from 'node:buffer';
import { spawn } from 'node:child_process';
import { copyFile, lstat, mkdir, readFile, rename, rm, statfs, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { collectCoverage, coverageShards } from './coverage-shards.js';
import { localLimits, localPlan, localScratch } from './local-plan.js';
import { runLocalPool } from './local-pool.js';
import { retainReports, publishReports } from './local-reports.js';
import {
  acquireWorkspace,
  cloneSource,
  copyTree,
  createSource,
  git,
  hash,
  publicSource,
  replaceBinary,
  replaceTree,
} from './local-workspace.js';

export async function runCommand(argv, directory, signal, extra = {}) {
  if (signal?.aborted) {
    return { ok: false, code: null, truncated: false, output: Buffer.alloc(0) };
  }
  const env = { ...process.env, ...extra, LOCAL_PARALLEL: '0' };
  for (const name of ['MAKEFLAGS', 'MFLAGS', 'MAKELEVEL', 'MAKEOVERRIDES', 'GNUMAKEFLAGS']) {
    delete env[name];
  }
  const child = spawn(argv[0], argv.slice(1), {
    cwd: directory,
    env,
    detached: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const chunks = [];
  let bytes = 0;
  let total = 0;
  const retain = (chunk) => {
    total += chunk.length;
    bytes += chunk.length;
    chunks.push(chunk);
    while (bytes > 1024 * 1024) {
      const excess = bytes - 1024 * 1024;
      const first = chunks[0];
      if (first.length <= excess) {
        bytes -= chunks.shift().length;
      } else {
        chunks[0] = first.subarray(excess);
        bytes -= excess;
      }
    }
  };
  child.stdout.on('data', retain);
  child.stderr.on('data', retain);
  let failure;
  child.on('error', (error) => {
    failure = String(error);
  });
  let force;
  const terminate = (name) => {
    if (child.pid) {
      try {
        process.kill(-child.pid, name);
      } catch (error) {
        if (error.code !== 'ESRCH') {
          failure = String(error);
        }
      }
    }
  };
  const abort = () => {
    terminate('SIGTERM');
    force = globalThis.setTimeout(() => terminate('SIGKILL'), 30000);
    force.unref();
  };
  signal?.addEventListener('abort', abort, { once: true });
  const code = await new Promise((resolve) => child.once('close', resolve));
  globalThis.clearTimeout(force);
  signal?.removeEventListener('abort', abort);
  return {
    ok: code === 0 && !failure && !signal?.aborted,
    code,
    error: failure,
    truncated: total > bytes,
    output: Buffer.concat(chunks, bytes),
  };
}

async function outputDirectory(directory) {
  await mkdir(directory, { recursive: true });
  assert.ok((await lstat(directory)).isDirectory(), 'Output directory cannot be a symlink.');
}

export function normalizeCoverage(report, source, destination) {
  const normalized = {};
  for (const [name, record] of Object.entries(report)) {
    if (name === 'total') {
      normalized.total = record;
      continue;
    }
    const relative = path.relative(source, name);
    assert.ok(
      relative &&
        relative !== '..' &&
        !relative.startsWith(`..${path.sep}`) &&
        !path.isAbsolute(relative),
      'Coverage source escaped its workspace.',
    );
    const target = path.join(destination, relative);
    assert.ok(!Object.hasOwn(normalized, target));
    normalized[target] = record.path ? { ...record, path: target } : record;
  }
  return normalized;
}

export async function runLocal(
  root,
  goals,
  requested = 'auto',
  { event = (kind, job) => console.log(`[${kind}] ${job.id}`), signal } = {},
) {
  const plan = localPlan(goals);
  const limits = localLimits(
    {
      cpus: os.availableParallelism(),
      total: os.totalmem(),
      available: process.availableMemory(),
      constrained: process.constrainedMemory(),
    },
    requested,
  );
  const active = await acquireWorkspace(root);
  const reports = path.join(active, 'reports');
  const sourceDirectory = path.join(active, 'source');
  const directories = new Map([['source', Promise.resolve(sourceDirectory)]]);
  const compileHashes = new Map();
  const summary = { goals, limits, status: 'failed', jobs: {} };
  let succeeded = false;
  try {
    await mkdir(reports);
    const source = await publicSource(root);
    summary.source = source.digest;
    const commit = await createSource(root, sourceDirectory, source);
    summary.snapshot = commit;
    let scratch;
    if (!process.env.PIPED_TEST_FILE_STREAM_DIRECTORY) {
      try {
        const space = await statfs('/dev/shm');
        scratch = localScratch(limits, plan.jobs, space.bavail * space.bsize);
      } catch (error) {
        if (error.code !== 'ENOENT') {
          throw error;
        }
      }
    }
    const workspace = (name) => {
      if (!directories.has(name)) {
        directories.set(
          name,
          (async () => {
            const directory = path.join(active, name);
            await cloneSource(root, sourceDirectory, directory);
            if (name !== 'development') {
              await copyTree(
                path.join(sourceDirectory, 'web/dist'),
                path.join(directory, 'web/dist'),
              );
            }
            return directory;
          })(),
        );
      }
      return directories.get(name);
    };
    console.log(
      `Local verification: up to ${limits.jobs} concurrent jobs; source ${source.digest.slice(0, 12)}.`,
    );
    summary.jobs = await runLocalPool(
      plan.jobs,
      limits,
      async (job, abort) => {
        const directory = await workspace(job.workspace);
        const result = await runCommand(
          job.argv,
          directory,
          abort,
          scratch ? { PIPED_TEST_FILE_STREAM_DIRECTORY: scratch } : {},
        );
        await writeFile(path.join(reports, `${job.id}.log`), result.output, { mode: 0o600 });
        assert.equal(
          (await publicSource(directory)).digest,
          source.digest,
          'A worker changed its public source snapshot.',
        );
        assert.equal(git(directory, ['rev-parse', 'HEAD']), commit);
        if (result.ok && job.id.startsWith('build-compile-')) {
          const filename = job.id.endsWith('production') ? 'piped' : 'piped-dev';
          compileHashes.set(filename, hash(await readFile(path.join(directory, 'bin', filename))));
        }
        result.reports = await retainReports(
          directory,
          reports,
          job.id,
          job.reports || [],
          result.ok,
        );
        delete result.output;
        return result;
      },
      { signal, availableMemory: () => process.availableMemory(), event },
    );
    assert.ok(
      Object.values(summary.jobs).every((job) => job.ok),
      'Local verification failed; see the job logs.',
    );
    if (plan.coverage) {
      const frontend = await workspace('coverage-web');
      const artifacts = path.join(active, 'coverage-shards');
      await mkdir(artifacts);
      const selected = coverageShards().filter((job) => summary.jobs[job.suite]);
      for (const job of selected) {
        const directory = await workspace(job.suite);
        const target = path.join(artifacts, `coverage-${commit}-${job.suite}`);
        await mkdir(target);
        await writeFile(path.join(target, `checked-${job.suite}.txt`), commit + '\n');
        for (const file of job.files) {
          const input = path.join(directory, 'test-results', file);
          const info = await lstat(input);
          assert.ok(
            info.isFile() && info.size > 0 && info.size <= 256 * 1024 ** 2,
            'Missing or invalid local coverage profile.',
          );
          const output = path.join(target, file);
          await mkdir(path.dirname(output), { recursive: true });
          await copyFile(input, output);
        }
      }
      const coverage = path.join(frontend, 'test-results/coverage');
      const rawCoverage = path.join(frontend, 'test-results/coverage-raw');
      await rename(coverage, rawCoverage);
      if (plan.coverage === 'all') {
        await collectCoverage(artifacts, coverage, commit, commit);
      } else {
        await mkdir(coverage);
        for (const job of selected) {
          for (const file of job.files) {
            const target = path.join(coverage, file.slice('coverage/'.length));
            await mkdir(path.dirname(target), { recursive: true });
            await copyFile(path.join(artifacts, `coverage-${commit}-${job.suite}`, file), target);
          }
        }
      }
      // Retain the local HTML/LCOV reports as well as the two mandatory JSON inputs.
      await rm(path.join(coverage, 'web'), { recursive: true });
      await copyTree(path.join(rawCoverage, 'web'), path.join(coverage, 'web'));
      const merge =
        plan.coverage === 'all'
          ? ['coverage-merge']
          : [
              '-o',
              'coverage-production',
              '-o',
              'coverage-development',
              '-o',
              'coverage-frontend',
              'coverage',
            ];
      for (const argv of [
        ['make', '--no-print-directory', '-j1', '-o', 'frontend', ...merge],
        ['node', 'web/scripts/check-coverage.mjs'],
      ]) {
        const result = await runCommand(argv, frontend, signal);
        await writeFile(
          path.join(reports, argv[0] === 'make' ? 'coverage-merge.log' : 'coverage-inventory.log'),
          result.output,
        );
        assert.ok(result.ok, 'Combined local coverage did not pass.');
      }
      for (const name of ['coverage-final.json', 'coverage-summary.json']) {
        const file = path.join(coverage, 'web', name);
        const normalized = normalizeCoverage(
          JSON.parse(await readFile(file, 'utf8')),
          frontend,
          root,
        );
        await writeFile(file, JSON.stringify(normalized));
      }
      summary.coverageDirectory = coverage;
    }
    assert.equal(
      (await publicSource(root)).digest,
      source.digest,
      'Checkout source changed during verification; outputs were not promoted.',
    );
    await outputDirectory(path.join(root, 'test-results'));
    if (summary.coverageDirectory) {
      await replaceTree(summary.coverageDirectory, path.join(root, 'test-results/coverage'));
      delete summary.coverageDirectory;
    }
    await publishReports(root, reports, summary.jobs);
    if (plan.builds.length) {
      await outputDirectory(path.join(root, 'bin'));
      for (const profile of plan.builds) {
        const directory = await workspace(profile === 'production' ? 'source' : 'development');
        const filename = profile === 'production' ? 'piped' : 'piped-dev';
        const binary = path.join(directory, 'bin', filename);
        assert.equal(
          hash(await readFile(binary)),
          compileHashes.get(filename),
          'Binary changed after compilation.',
        );
        await replaceBinary(binary, path.join(root, 'bin', filename), compileHashes.get(filename));
      }
    }
    const lastProfile = goals.filter((goal) => ['build', 'build-dev'].includes(goal)).at(-1);
    const lastAssets =
      lastProfile === 'build-dev' ? await workspace('development') : sourceDirectory;
    await replaceTree(path.join(lastAssets, 'web/dist'), path.join(root, 'web/dist'));
    summary.status = 'passed';
    succeeded = true;
  } catch (error) {
    summary.error = String(error);
  } finally {
    try {
      delete summary.coverageDirectory;
      await mkdir(reports, { recursive: true });
      await writeFile(
        path.join(reports, 'verification.json'),
        JSON.stringify(summary, null, 2) + '\n',
      );
      await outputDirectory(path.join(root, 'test-results'));
      await outputDirectory(path.join(root, 'test-results/local'));
      await replaceTree(reports, path.join(root, 'test-results/local/last'));
    } finally {
      await rm(active, { recursive: true });
    }
  }
  assert.ok(succeeded, summary.error);
  console.log('Local verification passed. Reports: test-results/local/last/');
  return summary;
}
