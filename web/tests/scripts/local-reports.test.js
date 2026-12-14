import assert from 'node:assert/strict';
import {
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  rm,
  symlink,
  truncate,
  writeFile,
} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { test } from 'vitest';
import { retainReports, publishReports } from '../../scripts/local-reports.js';
import { localPlan } from '../../scripts/local-plan.js';

async function fixture() {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-reports-'));
  const input = path.join(root, 'worker');
  const reports = path.join(root, 'retained');
  await mkdir(path.join(input, 'test-results/coverage'), { recursive: true });
  return { root, input, reports, cleanup: () => rm(root, { recursive: true, force: true }) };
}

test('suite plans retain every existing scanner, contract, native summary and race inventory report without changing the coverage artifact contract', () => {
  const full = localPlan(['check', 'coverage-all']);
  assert.deepEqual(full.jobs.find((job) => job.id === 'quality').reports, [
    'gosec-production.json',
    'gosec-development.json',
    'gosec-wasi.json',
    'test-contracts.json',
  ]);
  for (const profile of ['production', 'development']) {
    assert.deepEqual(full.jobs.find((job) => job.id === 'coverage-' + profile).reports, [
      'coverage/go-' + profile + '.txt',
    ]);
    for (const part of ['store', 'plugins-recovery', 'remaining']) {
      const id = `race-${profile}-${part}`;
      assert.deepEqual(full.jobs.find((job) => job.id === id).reports, [id + '.json']);
    }
  }
  assert.deepEqual(localPlan(['check-gosec']).jobs.at(-1).reports, [
    'gosec-production.json',
    'gosec-development.json',
    'gosec-wasi.json',
  ]);
  assert.deepEqual(localPlan(['check-test-contracts']).jobs.at(-1).reports, [
    'test-contracts.json',
  ]);
  assert.deepEqual(localPlan(['lint']).jobs.at(-1).reports, []);
});

test('report retention preserves exact bytes, private permissions, provenance hashes, nested summaries and the original output paths', async () => {
  const f = await fixture();
  try {
    await writeFile(path.join(f.input, 'test-results/report.json'), '[{"passed":true}]');
    await writeFile(
      path.join(f.input, 'test-results/coverage/go-production.txt'),
      'function summary',
    );
    const retained = await retainReports(
      f.input,
      f.reports,
      'quality',
      ['report.json', 'coverage/go-production.txt'],
      true,
    );
    assert.equal(retained.length, 2);
    assert.ok(retained.every((file) => /^[a-f0-9]{64}$/.test(file.digest)));
    assert.equal((await lstat(path.join(f.reports, retained[0].artifact))).mode & 0o777, 0o600);
    await publishReports(f.root, f.reports, {
      quality: { reports: retained },
      empty: { ok: true },
    });
    assert.equal(
      await readFile(path.join(f.root, 'test-results/report.json'), 'utf8'),
      '[{"passed":true}]',
    );
    assert.equal(
      await readFile(path.join(f.root, 'test-results/coverage/go-production.txt'), 'utf8'),
      'function summary',
    );
    await assert.rejects(
      publishReports(f.root, f.reports, { a: { reports: retained }, b: { reports: retained } }),
      /Duplicate/,
    );
    await writeFile(path.join(f.reports, retained[0].artifact), 'tampered');
    await assert.rejects(
      publishReports(f.root, f.reports, { quality: { reports: retained } }),
      /changed after verification/,
    );
    assert.equal(
      await readFile(path.join(f.root, 'test-results/report.json'), 'utf8'),
      '[{"passed":true}]',
    );
    await rm(path.join(f.reports, retained[0].artifact));
    await symlink(
      path.join(f.input, 'test-results/report.json'),
      path.join(f.reports, retained[0].artifact),
    );
    await assert.rejects(
      publishReports(f.root, f.reports, { quality: { reports: [retained[0]] } }),
      /bounded regular file/,
    );
    await rm(path.join(f.root, 'test-results/coverage'), { recursive: true });
    await symlink(
      path.join(f.input, 'test-results/coverage'),
      path.join(f.root, 'test-results/coverage'),
    );
    await assert.rejects(
      publishReports(f.root, f.reports, { quality: { reports: [retained[1]] } }),
      /parent cannot be a symlink/,
    );

    assert.deepEqual(
      (await readdir(path.join(f.root, 'test-results'))).filter((name) => name.includes('.local-')),
      [],
    );
  } finally {
    await f.cleanup();
  }
});

test('missing expected reports fail successful commands, while failed commands can retain partial diagnostics', async () => {
  const f = await fixture();
  try {
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['missing.json'], true),
      /ENOENT/,
    );
    assert.deepEqual(
      await retainReports(f.input, f.reports, 'quality', ['missing.json'], false),
      [],
    );
    assert.deepEqual(
      await retainReports('/missing/worker', f.reports, 'quality', ['missing.json'], false),
      [],
    );
    await assert.rejects(retainReports(f.input, f.reports, '../escape', [], true));
    for (const name of ['', '.', '../secret', '/absolute', 'coverage/../report.json']) {
      await assert.rejects(
        retainReports(f.input, f.reports, 'quality', [name], false),
        /Invalid report/,
      );
    }
  } finally {
    await f.cleanup();
  }
});

test('empty, oversized, symlinked and special report paths are rejected before publication', async () => {
  const f = await fixture();
  try {
    const input = path.join(f.input, 'test-results/report.json');
    await writeFile(input, '');
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['report.json'], true),
      /bounded regular/,
    );
    await truncate(input, 16 * 1024 * 1024 + 1);
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['report.json'], true),
      /bounded regular/,
    );
    await rm(input);
    await symlink(path.join(f.input, 'test-results/coverage'), input);
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['report.json'], false),
      /bounded regular/,
    );
    await rm(input);
    await mkdir(input);
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['report.json'], true),
      /bounded regular/,
    );
    await rm(input, { recursive: true });
    await rm(path.join(f.input, 'test-results/coverage'), { recursive: true });
    await symlink(f.root, path.join(f.input, 'test-results/coverage'));
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['coverage/report.json'], true),
      /directory cannot be a symlink/,
    );
    await rm(path.join(f.input, 'test-results'), { recursive: true });
    await symlink(f.root, path.join(f.input, 'test-results'));
    await assert.rejects(
      retainReports(f.input, f.reports, 'quality', ['report.json'], true),
      /directory cannot be a symlink/,
    );
  } finally {
    await f.cleanup();
  }
});
