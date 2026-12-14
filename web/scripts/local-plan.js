import assert from 'node:assert/strict';
import { expandCoverage } from './coverage-shards.js';
import { expandRace } from './race-shards.js';
import { fullVerificationMatrix } from './verification-scope.js';

export function localLimits({ cpus, total, available, constrained = 0 }, requested = 'auto') {
  assert.ok(
    Number.isFinite(available) && available >= 768 * 1024 ** 2,
    'Not enough available RAM to start verification.',
  );
  assert.ok(Number.isFinite(total) && total > 0 && Number.isInteger(cpus) && cpus > 0);
  const effective = constrained > 0 ? Math.min(total, constrained) : total;
  const reserve = Math.max(512 * 1024 ** 2, Math.min(2 * 1024 ** 3, effective * 0.15));
  const budget = Math.max(256 * 1024 ** 2, Math.min(available, effective) - reserve);
  const cpuLimit = Math.max(1, Math.floor(cpus / 2));
  let jobs = Math.min(20, cpuLimit);
  if (requested !== 'auto') {
    assert.match(
      requested,
      /^(?:[1-9]|1[0-9]|20)$(?![\s\S])/,
      'LOCAL_JOBS must be auto or an integer from 1 to 20.',
    );
    jobs = Math.min(Number(requested), cpuLimit);
  }
  return { jobs, budget, reserve };
}

export function localScratch(limits, jobs, available) {
  const streamingJobs = jobs.filter((job) => job.memory === 4096).length;
  if (!streamingJobs) {
    return undefined;
  }
  const streams = Math.max(
    1,
    Math.min(streamingJobs, limits.jobs, Math.floor(limits.budget / (4 * 1024 ** 3))),
  );
  return available >= streams * 2.5 * 1024 ** 3 ? '/dev/shm' : undefined;
}

export function localPlan(goals) {
  const allowed = [
    'check',
    'test',
    'test-production',
    'test-development',
    'test-race-production',
    'test-race-development',
    'test-frontend',
    'coverage',
    'coverage-all',
    'build',
    'build-dev',
    'lint',
    'check-static',
    'check-vuln',
    'check-gosec',
    'check-test-contracts',
  ];
  assert.ok(
    goals.length > 0 && goals.every((goal) => allowed.includes(goal)),
    'Unknown local verification goal.',
  );
  const requested = new Set(goals);
  const logical = fullVerificationMatrix();
  const selected = [];
  const add = (name) => selected.push(logical.find((item) => item.suite === name));
  const fullCheck = requested.has('check');
  const fullTest = fullCheck || requested.has('test');
  const frontend = fullTest || requested.has('test-frontend');
  const staticCheck = fullCheck || requested.has('check-static');
  if (staticCheck && frontend) {
    add('quality');
  } else {
    const targets = staticCheck
      ? ['check-static']
      : ['lint', 'check-vuln', 'check-gosec', 'check-test-contracts'].filter((goal) =>
          requested.has(goal),
        );
    if (targets.length) {
      selected.push({ suite: 'static', command: `make ${targets.join(' ')}` });
    }
    if (frontend) {
      selected.push({ suite: 'frontend', command: 'make test-frontend' });
    }
  }
  for (const profile of ['production', 'development']) {
    if (fullTest || requested.has(`test-${profile}`)) {
      add(profile);
    }
    if (fullTest || requested.has(`test-race-${profile}`)) {
      add(`race-${profile}`);
    }
  }
  const coverage = requested.has('coverage-all')
    ? 'all'
    : requested.has('coverage')
      ? 'partial'
      : null;
  if (coverage) {
    add('coverage');
  }
  const jobs = selected.length ? expandRace(expandCoverage(selected)) : [];
  const verification = jobs.filter(
    (job) =>
      coverage !== 'partial' ||
      !['coverage-postgres', 'coverage-mariadb', 'coverage-mysql'].includes(job.suite),
  );
  const builds = ['production', 'development'].filter((profile) =>
    requested.has(profile === 'production' ? 'build' : 'build-dev'),
  );
  const staticReports = [];
  if (staticCheck || requested.has('check-gosec')) {
    staticReports.push('gosec-production.json', 'gosec-development.json', 'gosec-wasi.json');
  }
  if (staticCheck || requested.has('check-test-contracts')) {
    staticReports.push('test-contracts.json');
  }
  const plan = verification.map((job) => {
    let memory = 3072;
    if (
      ['production', 'development', 'coverage-production', 'coverage-development'].includes(
        job.suite,
      ) ||
      job.suite.endsWith('plugins-recovery')
    ) {
      memory = 4096;
    } else if (job.suite.endsWith('-store') || ['frontend', 'coverage-web'].includes(job.suite)) {
      memory = 2048;
    }
    let reports = [];
    if (['quality', 'static'].includes(job.suite)) {
      reports = staticReports;
    } else if (job.suite.startsWith('race-')) {
      reports = [job.suite + '.json'];
    } else if (['coverage-production', 'coverage-development'].includes(job.suite)) {
      reports = ['coverage/go-' + job.suite.slice('coverage-'.length) + '.txt'];
    }
    return {
      reports,
      id: job.suite,
      argv: [
        'make',
        '--no-print-directory',
        '-j1',
        '-o',
        'frontend',
        ...job.command.split(' ').slice(1),
      ],
      needs: ['assets-production'],
      workspace: job.suite === 'development' ? 'test-development' : job.suite,
      memory,
    };
  });
  const productionAssets = plan.length > 0 || builds.includes('production');
  if (productionAssets) {
    plan.unshift({
      id: 'assets-production',
      argv: ['npm', '--prefix', 'web', 'run', 'build'],
      needs: [],
      workspace: 'source',
      memory: 1536,
    });
  }
  for (const profile of builds) {
    const workspace = profile === 'production' ? 'source' : 'development';
    if (profile === 'development') {
      plan.push({
        id: 'assets-development',
        argv: ['npm', '--prefix', 'web', 'run', 'build:development'],
        needs: [],
        workspace,
        memory: 1536,
      });
    }
    const compile = `build-compile-${profile}`;
    plan.push({
      id: compile,
      argv: [
        'make',
        '--no-print-directory',
        '-j1',
        '-o',
        profile === 'production' ? 'frontend' : 'frontend-dev',
        compile,
      ],
      needs: [`assets-${profile}`],
      workspace,
      memory: 2048,
    });
    for (const check of ['isolation', 'scan']) {
      const id = `build-${check}-${profile}`;
      plan.push({
        id,
        argv: ['make', '--no-print-directory', '-j1', '-o', compile, id],
        needs: [compile],
        workspace,
        memory: check === 'scan' ? 2048 : 1024,
      });
    }
  }
  return { jobs: plan, coverage, builds };
}
