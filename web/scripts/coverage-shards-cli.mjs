import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import process from 'node:process';
import { collectCoverage } from './coverage-shards.js';

assert.equal(process.argv.length, 3, 'use a downloaded coverage artifact directory');
const git = (...args) =>
  execFileSync('git', args, { encoding: 'utf8', timeout: 10000, maxBuffer: 4096 }).trim();
const commit = git('rev-parse', 'HEAD');
assert.match(process.env.GITHUB_SHA, /^[a-f0-9]{40}$(?![\s\S])/);
assert.equal(git('rev-parse', '--verify', `${process.env.GITHUB_SHA}^{commit}`), commit);
await collectCoverage(process.argv[2], 'test-results/coverage', process.env.GITHUB_SHA, commit);
