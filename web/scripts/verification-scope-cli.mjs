import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { appendFile, mkdir, writeFile } from 'node:fs/promises';
import process from 'node:process';
import { setTimeout } from 'node:timers/promises';
import { expandCoverage } from './coverage-shards.js';
import { expandRace } from './race-shards.js';
import {
  awaitMainVerification,
  trustedMainVerification,
  verificationMatrix,
} from './verification-scope.js';

function command(name, args) {
  const result = spawnSync(name, args, {
    encoding: 'utf8',
    timeout: 20000,
    maxBuffer: 2 * 1024 * 1024,
  });
  assert.equal(result.status, 0, `${name} could not inspect verification inputs`);
  return result.stdout;
}

function lookup(sha) {
  const endpoint = `repos/dj0rdj3/piped/actions/workflows/verify.yml/runs?head_sha=${sha}&event=push&branch=main&per_page=100`;
  return JSON.parse(
    command('gh', [
      'api',
      '--hostname',
      'github.com',
      '-H',
      'X-GitHub-Api-Version: 2026-03-10',
      endpoint,
    ]),
  ).workflow_runs;
}

const [mode] = process.argv.slice(2);
assert.equal(process.argv.length, 3, 'use exactly one verification mode');
assert.ok(mode === 'scope' || mode === 'release', 'use scope or release');
const requested = process.env.GITHUB_SHA;
assert.match(requested, /^[a-f0-9]{40}$(?![\s\S])/);
const sha = command('git', ['rev-parse', 'HEAD']).trim();
assert.equal(
  command('git', ['rev-parse', '--verify', `${requested}^{commit}`]).trim(),
  sha,
  'checkout does not match verification',
);
assert.ok(process.env.GITHUB_OUTPUT, 'missing workflow output file');
if (mode === 'release') {
  assert.equal(process.env.GITHUB_REPOSITORY, 'dj0rdj3/piped', 'unexpected release repository');
  const result = await awaitMainVerification(sha, lookup, () => setTimeout(15000));
  await appendFile(process.env.GITHUB_OUTPUT, `reuse=${result.reuse}\ncommit=${result.commit}\n`);
  console.log(
    result.reuse
      ? `Reusing successful main verification run ${result.run} for ${sha}.`
      : 'No matching main verification; the release will run its own checks.',
  );
} else {
  let parent = null;
  let verified = null;
  let paths = [];
  try {
    assert.equal(
      process.env.GITHUB_REPOSITORY,
      'dj0rdj3/piped',
      'no trusted upstream baseline for this repository',
    );
    parent = command('git', ['rev-parse', 'HEAD^']).trim();
    assert.match(parent, /^[a-f0-9]{40}$(?![\s\S])/);
    const run = trustedMainVerification(lookup(parent), parent);
    verified = run?.status === 'completed' && run.conclusion === 'success' ? run.id : null;
    paths = command('git', ['diff', '--no-renames', '--name-only', '-z', parent, sha, '--'])
      .split('\0')
      .filter(Boolean);
  } catch {
    console.log('A verified parent could not be established; requiring complete verification.');
  }
  const matrix = verificationMatrix(paths, verified !== null);
  const execution = expandRace(expandCoverage(matrix));
  await mkdir('test-results', { recursive: true });
  await writeFile(
    'test-results/verification-scope.json',
    `${JSON.stringify({ commit: sha, parent, verifiedParentRun: verified, paths, suites: execution.map((item) => item.suite) }, null, 2)}\n`,
  );
  await appendFile(
    process.env.GITHUB_OUTPUT,
    `matrix=${JSON.stringify({ include: execution })}\ncoverage=${matrix.some((item) => item.suite === 'coverage')}\n`,
  );
  console.log(`Required suites: ${execution.map((item) => item.suite).join(', ')}.`);
}
