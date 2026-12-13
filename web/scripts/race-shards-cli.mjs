import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdir, rm, writeFile } from 'node:fs/promises';
import process from 'node:process';
import { raceFlags, racePackages } from './race-shards.js';

const [profile, part, ...patterns] = process.argv.slice(2);
const flags = raceFlags(profile, part);
assert.ok(patterns.length > 0, 'use the complete Makefile package inventory');
assert.equal(process.env.CGO_ENABLED, '1', 'race tests require CGO_ENABLED=1');
const report = `test-results/race-${profile}-${part}.json`;
await mkdir('test-results', { recursive: true });
await rm(report, { force: true });
const inventory = execFileSync('go', ['run', './scripts/test-go', 'list', ...flags, ...patterns], {
  encoding: 'utf8',
  timeout: 120000,
  maxBuffer: 4 * 1024 * 1024,
})
  .trim()
  .split('\n');
const packages = racePackages(inventory, part);
execFileSync('go', ['run', './scripts/test-go', 'test', ...flags, '-timeout=30m', ...packages], {
  stdio: 'inherit',
});
await writeFile(
  report,
  `${JSON.stringify({ profile, part, inventory, packages, result: 'passed' }, null, 2)}\n`,
  {
    flag: 'wx',
  },
);
