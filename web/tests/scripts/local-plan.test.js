import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import path from 'node:path';
import process from 'node:process';
import { setTimeout as delay } from 'node:timers/promises';
import { test } from 'vitest';
import { localLimits, localPlan, localScratch } from '../../scripts/local-plan.js';
import { runLocalPool } from '../../scripts/local-pool.js';

const GiB = 1024 ** 3;
const hardware = { cpus: 8, total: 12 * GiB, available: 9 * GiB };

test('local resource admission reserves RAM, respects cgroups and CPUs, and accepts bounded explicit overrides', () => {
  assert.equal(localLimits(hardware).jobs, 4);
  assert.equal(localLimits({ ...hardware, cpus: 1 }).jobs, 1);
  assert.equal(
    localLimits({ ...hardware, cpus: 128, total: 256 * GiB, available: 200 * GiB }).jobs,
    20,
  );
  assert.ok(localLimits({ ...hardware, constrained: 4 * GiB }).budget < 4 * GiB);
  assert.equal(localLimits({ cpus: 2, total: GiB, available: GiB }).jobs, 1);
  assert.equal(localLimits(hardware, '20').jobs, 4);
  assert.equal(localLimits(hardware, '1').jobs, 1);
  assert.ok(localLimits(hardware).budget < hardware.available - GiB);
  for (const value of ['0', '21', '2.0', '2\n', 'two', '-1']) {
    assert.throws(() => localLimits(hardware, value));
  }
  for (const broken of [{ available: GiB / 2 }, { total: 0 }, { cpus: 0 }]) {
    assert.throws(() => localLimits({ ...hardware, ...broken }));
  }
});

test('check retains quality, both complete native suites and every race partition without filtering cases', () => {
  const plan = localPlan(['check', 'test', 'test-production', 'check-static', 'lint']);
  assert.deepEqual(
    plan.jobs.map((job) => job.id),
    [
      'assets-production',
      'quality',
      'production',
      'race-production-store',
      'race-production-plugins-recovery',
      'race-production-remaining',
      'development',
      'race-development-store',
      'race-development-plugins-recovery',
      'race-development-remaining',
    ],
  );
  assert.deepEqual(plan.jobs.find((job) => job.id === 'quality').argv.slice(-2), [
    'check-static',
    'test-frontend',
  ]);
  for (const job of plan.jobs.slice(1)) {
    assert.deepEqual(job.needs, ['assets-production']);
    assert.doesNotMatch(job.argv.join(' '), /(?:-run|-skip|-short|-timeout)(?:=| )/);
    assert.ok(job.argv.includes('-j1'));
  }
  assert.equal(new Set(plan.jobs.map((job) => job.id)).size, plan.jobs.length);
  assert.equal(plan.jobs.find((job) => job.id === 'race-production-store').memory, 2048);
  assert.equal(plan.jobs.find((job) => job.id === 'race-production-remaining').memory, 3072);
  assert.equal(plan.jobs.find((job) => job.id === 'race-production-plugins-recovery').memory, 4096);
});

test('coverage keeps six producers and all database families, while individual goals retain their scope', () => {
  const full = localPlan(['coverage-all', 'coverage']);
  assert.equal(full.coverage, 'all');
  assert.deepEqual(
    full.jobs.slice(1).map((job) => job.id),
    [
      'coverage-production',
      'coverage-development',
      'coverage-postgres',
      'coverage-mariadb',
      'coverage-mysql',
      'coverage-web',
    ],
  );
  for (const image of ['postgres:18', 'mariadb:11.8', 'mysql:8.4']) {
    assert.ok(full.jobs.some((job) => job.argv.includes(`DATABASE_COVERAGE_IMAGES=${image}`)));
  }
  const partial = localPlan(['coverage']);
  assert.equal(partial.coverage, 'partial');
  assert.deepEqual(
    partial.jobs.slice(1).map((job) => job.id),
    ['coverage-production', 'coverage-development', 'coverage-web'],
  );
  assert.deepEqual(
    localPlan(['test-production']).jobs.map((job) => job.id),
    ['assets-production', 'production'],
  );
  assert.deepEqual(
    localPlan(['test-development']).jobs.map((job) => job.id),
    ['assets-production', 'development'],
  );
  assert.equal(localPlan(['test-race-development']).jobs.length, 4);
  assert.deepEqual(
    localPlan(['test-frontend']).jobs.map((job) => job.id),
    ['assets-production', 'frontend'],
  );
  assert.deepEqual(localPlan(['check-static']).jobs.at(-1).argv.slice(-1), ['check-static']);
  assert.deepEqual(
    localPlan(['lint', 'check-vuln', 'check-gosec', 'check-test-contracts'])
      .jobs.at(-1)
      .argv.slice(-4),
    ['lint', 'check-vuln', 'check-gosec', 'check-test-contracts'],
  );
  for (const invalid of [[], ['setup'], ['check', 'unknown']]) {
    assert.throws(() => localPlan(invalid));
  }
});

test('both builds compile separately and require isolation and vulnerability scans on the same compiled binary', () => {
  const combined = localPlan(['test-development', 'build-dev']);
  assert.notEqual(
    combined.jobs.find((job) => job.id === 'development').workspace,
    combined.jobs.find((job) => job.id === 'assets-development').workspace,
  );

  for (const goals of [['build'], ['build-dev'], ['build', 'build-dev']]) {
    const plan = localPlan(goals);
    for (const [goal, profile] of [
      ['build', 'production'],
      ['build-dev', 'development'],
    ]) {
      const jobs = plan.jobs.filter((job) => job.id.endsWith(profile));
      assert.equal(jobs.length, goals.includes(goal) ? 4 : 0);
      if (goals.includes(goal)) {
        assert.deepEqual(jobs.find((job) => job.id === `build-compile-${profile}`).needs, [
          `assets-${profile}`,
        ]);
        for (const kind of ['isolation', 'scan']) {
          const job = jobs.find((item) => item.id === `build-${kind}-${profile}`);
          assert.deepEqual(job.needs, [`build-compile-${profile}`]);
          assert.equal(job.workspace, profile === 'production' ? 'source' : 'development');
        }
      }
    }
  }
});

test('existing Make commands delegate once locally, CI stays serial inside each job, and explicit serial mode remains available', () => {
  const dry = (args, ci) =>
    execFileSync('make', ['--no-print-directory', '-n', ...args], {
      cwd: path.resolve('..'),
      encoding: 'utf8',
      stdio: 'pipe',
      env: {
        ...process.env,
        CI: ci,
        MAKEFLAGS: '',
        LOCAL_PARALLEL: undefined,
      },
    });
  const local = dry(['check', 'coverage-all', 'build', 'build-dev'], '');
  assert.equal(local.match(/local-verification-cli\.mjs/g)?.length, 1);
  assert.match(local, /"auto" check coverage-all build build-dev/);
  for (const args of [
    ['build', 'build-dev'],
    ['LOCAL_PARALLEL=0', 'build', 'build-dev'],
  ]) {
    const worker = dry(args, 'true');
    assert.doesNotMatch(worker, /local-verification/);
    assert.match(worker, /CGO_ENABLED=0 go build -buildvcs=false -trimpath -o bin\/piped /);
    assert.match(
      worker,
      /CGO_ENABLED=0 go build -buildvcs=false -tags development -trimpath -o bin\/piped-dev /,
    );
    assert.match(worker, /check:production -- ..\/bin\/piped/);
    assert.match(worker, /check:development -- ..\/bin\/piped-dev/);
    assert.equal(worker.match(/govulncheck@.* -mode=binary /g)?.length, 2);
  }
  assert.match(dry(['install', 'LOCAL_JOBS=1'], ''), /"1" +build/);
  assert.match(dry([], ''), /sh scripts\/setup.sh/);
  for (const override of [
    'GO_PACKAGES=./internal/cachefixture',
    'GO_COVER_PACKAGES=./internal/cachefixture',
    'GO_TEST=custom-test-wrapper',
    'GOCACHE=/custom/cache',
    'GOPATH=/custom/modules',
    'npm_config_cache=/custom/npm',
    'DATABASE_COVERAGE_IMAGES=postgres:18',
    'DATABASE_COVERAGE_REPORT=custom.json',
  ]) {
    const result = dry(['-o', 'frontend', 'test-production', override], '');
    assert.doesNotMatch(result, /local-verification-cli/);
    assert.match(result, /CGO_ENABLED=0 .* test /);
  }
  const filtered = dry(
    ['-o', 'frontend', 'test-production', 'GO_PACKAGES=./internal/cachefixture'],
    '',
  );
  assert.ok(filtered.trim().endsWith('./internal/cachefixture'));
  assert.match(
    dry(['-o', 'frontend', 'test-production', 'GO_TEST=custom-test-wrapper'], ''),
    /CGO_ENABLED=0 custom-test-wrapper test /,
  );
  assert.throws(
    () => dry(['test-production', 'GO_PACKAGES=./internal/cachefixture', 'LOCAL_PARALLEL=1'], ''),
    /Use LOCAL_PARALLEL=0/,
  );
});

const job = (id, memory = 1024, needs = []) => ({ id, memory, needs });
const limits = { jobs: 2, budget: 3 * GiB, reserve: GiB };

test('independent jobs actually overlap while dependency, slot and memory limits remain enforced', async () => {
  let active = 0;
  let peak = 0;
  const started = [];
  const finished = [];
  const result = await runLocalPool(
    [job('a'), job('b'), job('c', 1024, ['a', 'b'])],
    limits,
    async (item) => {
      if (item.id === 'c') {
        assert.deepEqual([...finished].sort(), ['a', 'b']);
      }
      started.push(item.id);
      peak = Math.max(peak, ++active);
      await delay(20);
      active--;
      finished.push(item.id);
      return { ok: true };
    },
  );
  assert.equal(peak, 2);
  assert.deepEqual(started, ['a', 'b', 'c']);
  assert.ok(Object.values(result).every((item) => item.ok));
  peak = 0;
  await runLocalPool([job('a', 2048), job('b', 2048)], limits, async () => {
    peak = Math.max(peak, ++active);
    await delay(10);
    active--;
    return { ok: true };
  });
  assert.equal(peak, 1, 'RAM budget must serialize jobs even when a CPU slot is free');
});

test('live memory pressure defers work, and low-memory hosts can still run a single existing suite', async () => {
  let active = 0;
  let peak = 0;
  let admitted = 0;
  await runLocalPool(
    [job('a'), job('b')],
    limits,
    async () => {
      peak = Math.max(peak, ++active);
      await delay(10);
      active--;
      return { ok: true };
    },
    {
      availableMemory: () => (admitted ? GiB : 4 * GiB),
      event: (kind) => {
        admitted += kind === 'started' ? 1 : -1;
      },
    },
  );
  assert.equal(peak, 1);
  const result = await runLocalPool(
    [job('heavy', 4096)],
    { ...limits, budget: GiB / 2 },
    async () => ({ ok: true }),
  );
  assert.equal(result.heavy.ok, true);
});

test('failed and thrown jobs block dependants, keep independent checks running, and cancellation admits no new work', async () => {
  const events = [];
  const result = await runLocalPool(
    [job('a'), job('b'), job('c', 1, ['a'])],
    limits,
    async (item) => {
      if (item.id === 'a') {
        throw new Error('deliberate defect');
      }
      return { ok: true };
    },
    { event: (kind, item) => events.push(`${kind}:${item.id}`) },
  );
  assert.equal(result.a.ok, false);
  assert.match(result.a.error, /deliberate defect/);
  assert.deepEqual(result.c, { ok: false, blocked: true });
  assert.equal(result.b.ok, true);
  assert.ok(events.includes('failed:a'));
  const abort = new AbortController();
  const cancelled = await runLocalPool(
    [job('a'), job('b')],
    { ...limits, jobs: 1 },
    async () => {
      abort.abort();
      return { ok: false };
    },
    { signal: abort.signal },
  );
  assert.equal(cancelled.b.blocked, true);
  const pressure = await runLocalPool([job('a')], limits, () => assert.fail('must not start'), {
    availableMemory: () => GiB / 2,
  });
  assert.match(pressure.a.error, /RAM/);
});

test('invalid or cyclic job graphs fail before executing any work', async () => {
  for (const invalid of [
    [job('a'), job('a')],
    [job('a', 0)],
    [job('a', 1, ['missing'])],
    [job('a', 1, ['b']), job('b', 1, ['a'])],
  ]) {
    await assert.rejects(runLocalPool(invalid, limits, () => assert.fail('invalid jobs ran')));
  }
  await assert.rejects(runLocalPool([], { ...limits, jobs: 0 }, () => assert.fail()));
});

test('memory-backed file fixtures reserve scratch capacity for all possible concurrent streaming suites', () => {
  const full = localPlan(['check', 'coverage-all']).jobs;
  const roomy = { jobs: 4, budget: 24 * GiB };
  assert.equal(
    localScratch(roomy, full, 3 * GiB),
    undefined,
    'a small mount must not be shared by four large transfers',
  );
  assert.equal(localScratch(roomy, full, 11 * GiB), '/dev/shm');
  assert.equal(localScratch({ ...roomy, jobs: 1 }, full, 3 * GiB), '/dev/shm');
  assert.equal(
    localScratch({ ...roomy, budget: 7 * GiB }, full, 3 * GiB),
    '/dev/shm',
    'the RAM budget limits these suites to one at a time',
  );
  assert.equal(localScratch(roomy, localPlan(['test-production']).jobs, 3 * GiB), '/dev/shm');
  assert.equal(localScratch(roomy, localPlan(['build']).jobs, 3 * GiB), undefined);
  assert.equal(localScratch({ ...roomy, budget: GiB }, full, 2 * GiB), undefined);
});
