import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';
import {
  awaitMainVerification,
  fullVerificationMatrix,
  trustedMainVerification,
  verificationMatrix,
} from '../../scripts/verification-scope.js';

const root = path.resolve('..');
const sha = '1234567890abcdef1234567890abcdef12345678';

function receipt(commit = sha) {
  return {
    id: 100,
    path: '.github/workflows/verify.yml',
    event: 'push',
    head_branch: 'main',
    head_sha: commit,
    status: 'completed',
    conclusion: 'success',
    repository: { id: 1470841029, owner: { id: 51521841 } },
    head_repository: { id: 1470841029 },
  };
}

const suites = (matrix) => matrix.map((item) => item.suite).sort();

test('unknown or backend inputs always require every original verification suite', () => {
  const expected = [
    'quality',
    'production',
    'development',
    'race-production',
    'race-development',
    'coverage',
    'browsers',
    'updates',
    'capacity',
    'artifacts',
    'install',
  ].sort();
  assert.deepEqual(suites(fullVerificationMatrix()), expected);
  for (const file of [
    'internal/recovery/upgrade.go',
    'go.mod',
    'go.sum',
    'Dockerfile',
    'compose.yaml',
    '.env.example',
    'Makefile',
    'scripts/test-go/main.go',
    'tests/_go/internal/store/db_test.go',
    'web/package-lock.json',
    'web/vite.config.js',
    'web/scripts/check-build.mjs',
    'web/src/backend.go',
    'web/src/backend.wasm',
    'website/backend.go',
    'docs/unknown.sh',
    'website/unknown.js',
    'web/src/../internal/file.ts',
    '/web/src/App.vue',
    'README.md\n',
    'web/src/unknown.bin',
  ]) {
    assert.deepEqual(suites(verificationMatrix([file], true)), expected, file);
    assert.deepEqual(
      suites(verificationMatrix(['web/scripts/release-metadata.js', file], true)),
      expected,
      file,
    );
  }
  assert.deepEqual(suites(verificationMatrix(['README.md'], false)), expected);
  assert.deepEqual(suites(verificationMatrix([], true)), expected);
  const mutated = fullVerificationMatrix();
  mutated[0].command = 'true';
  assert.equal(fullVerificationMatrix()[0].command, 'make check-static test-frontend');
});

test('verified unchanged backend inputs permit only the appropriate fresh frontend, tooling and docs checks', () => {
  for (const file of [
    'web/src/App.vue',
    'web/tests/src/App.test.ts',
    'web/tests/support/dom.js',
    'web/index.html',
  ]) {
    assert.deepEqual(suites(verificationMatrix([file], true)), [
      'artifacts',
      'browsers',
      'frontend',
    ]);
  }
  for (const file of [
    'web/scripts/release-metadata.js',
    'web/scripts/release-metadata-cli.mjs',
    'web/scripts/verification-scope.js',
    'web/scripts/verification-scope-cli.mjs',
    'web/tests/scripts/release-metadata.test.js',
    'web/tests/scripts/release-gates.test.js',
    'web/tests/scripts/verification-scope.test.js',
    '.github/workflows/verify.yml',
    '.github/workflows/release.yml',
    '.github/workflows/promote-release-image.yml',
  ]) {
    assert.deepEqual(suites(verificationMatrix([file], true)), ['frontend'], file);
  }
  for (const file of [
    'README.md',
    'DEV.md',
    'REQUIREMENTS.md',
    'SECURITY.md',
    'docs/OPERATIONS.md',
    'web/site/docs/index.html',
    '.github/workflows/pages.yml',
  ]) {
    assert.deepEqual(suites(verificationMatrix([file], true)), ['docs'], file);
  }
  assert.deepEqual(suites(verificationMatrix(['web/site/contents.js'], true)), [
    'docs',
    'frontend',
  ]);
  const mixed = verificationMatrix(
    ['docs/DECISIONS.md', 'web/src/App.vue', 'web/scripts/release-metadata.js'],
    true,
  );
  assert.deepEqual(suites(mixed), ['artifacts', 'browsers', 'docs', 'frontend']);
  const frontend = mixed.find((item) => item.suite === 'frontend').command;
  for (const required of [
    'run lint',
    'run format:check',
    'run test:coverage',
    'run check:tooling',
  ]) {
    assert.ok(frontend.includes(required), required);
  }
  assert.equal(
    mixed.find((item) => item.suite === 'docs').command,
    'npm --prefix web run site:build',
  );
});

test('reused main checks bind exact source, workflow, event and immutable repository identities', () => {
  assert.equal(trustedMainVerification([receipt()], sha).id, 100);
  const mutations = [
    (value) => {
      value.id = '100';
    },
    (value) => {
      value.id = 0;
    },
    (value) => {
      value.path = '.github/workflows/untrusted.yml';
    },
    (value) => {
      value.event = 'pull_request';
    },
    (value) => {
      value.head_branch = 'feature';
    },
    (value) => {
      value.head_sha = 'a'.repeat(40);
    },
    (value) => {
      value.repository.id = 1;
    },
    (value) => {
      value.repository.owner.id = 1;
    },
    (value) => {
      value.head_repository.id = 1;
    },
    (value) => {
      delete value.repository;
    },
    (value) => {
      delete value.head_repository;
    },
  ];
  for (const mutate of mutations) {
    const value = receipt();
    mutate(value);
    assert.equal(trustedMainVerification([value], sha), undefined);
  }
  const failed = { ...receipt(), id: 101, conclusion: 'failure' };
  assert.equal(
    trustedMainVerification([receipt(), failed], sha),
    failed,
    'an older success must not hide a later failure',
  );
  assert.throws(() => trustedMainVerification({}, sha));
  assert.throws(() => trustedMainVerification([], `${sha}\n`));
});

test('release waits for the exact main run, blocks failure and falls back only when no run exists', async () => {
  const pending = { ...receipt(), status: 'queued', conclusion: null };
  const responses = [[], [pending], [{ ...pending, status: 'in_progress' }], [receipt()]];
  let pauses = 0;
  const result = await awaitMainVerification(
    sha,
    async (requested) => {
      assert.equal(requested, sha);
      return responses.shift();
    },
    async () => {
      pauses += 1;
    },
  );
  assert.deepEqual(result, { reuse: true, commit: sha, run: 100 });
  assert.equal(pauses, 3);
  for (const conclusion of ['failure', 'cancelled', 'skipped', null]) {
    await assert.rejects(
      awaitMainVerification(
        sha,
        async () => [{ ...receipt(), conclusion }],
        async () => {},
      ),
      /main verification did not pass/,
    );
  }
  pauses = 0;
  assert.deepEqual(
    await awaitMainVerification(
      sha,
      async () => [],
      async () => {
        pauses += 1;
      },
    ),
    { reuse: false, commit: '', run: null },
  );
  assert.equal(pauses, 3);
  await assert.rejects(
    awaitMainVerification(
      sha,
      async () => [pending],
      async () => {},
      2,
    ),
    /wait budget/,
  );
  await assert.rejects(
    awaitMainVerification(
      sha,
      async () => {
        throw new Error('API unavailable');
      },
      async () => {},
    ),
    /API unavailable/,
  );
});

test('scope CLI records real Git input equivalence, fails closed and preserves exact release identity', async () => {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-verification-scope-'));
  const environment = { ...process.env, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null' };
  for (const name of [
    'GIT_DIR',
    'GIT_WORK_TREE',
    'GIT_INDEX_FILE',
    'GIT_OBJECT_DIRECTORY',
    'GIT_ALTERNATE_OBJECT_DIRECTORIES',
  ]) {
    delete environment[name];
  }
  const git = (...args) => {
    const result = spawnSync('git', args, { cwd: directory, env: environment, encoding: 'utf8' });
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  };
  const commit = (...files) => {
    git('add', '--', ...files);
    git(
      '-c',
      'user.name=Verification fixture',
      '-c',
      'user.email=fixture@example.invalid',
      '-c',
      'commit.gpgsign=false',
      '-c',
      'core.hooksPath=/dev/null',
      'commit',
      '-qm',
      'fixture',
    );
    return git('rev-parse', 'HEAD');
  };
  try {
    git('init', '--initial-branch=main', '--template=');
    await writeFile(path.join(directory, 'go.mod'), 'module fixture\n');
    const parent = commit('go.mod');
    const output = path.join(directory, 'workflow-output');
    const api = path.join(directory, 'api.json');
    const calls = path.join(directory, 'calls.jsonl');
    const bin = path.join(directory, 'bin');
    await mkdir(bin);
    await writeFile(
      path.join(bin, 'gh'),
      `#!${process.execPath}\nconst fs = require('node:fs');\nfs.appendFileSync(process.env.SCOPE_CALLS, JSON.stringify(process.argv.slice(2))+'\\n');\nif(process.env.SCOPE_API_ERROR) process.exit(1);\nprocess.stdout.write(fs.readFileSync(process.env.SCOPE_API));\n`,
      { mode: 0o700 },
    );
    const invoke = async (mode, records, overrides = {}) => {
      await writeFile(api, JSON.stringify({ workflow_runs: records }));
      await writeFile(output, '');
      return spawnSync(
        process.execPath,
        [path.join(root, 'web/scripts/verification-scope-cli.mjs'), mode],
        {
          cwd: directory,
          encoding: 'utf8',
          timeout: 5000,
          env: {
            ...environment,
            PATH: `${bin}${path.delimiter}${process.env.PATH}`,
            GITHUB_REPOSITORY: 'dj0rdj3/piped',
            GITHUB_SHA: git('rev-parse', 'HEAD'),
            GITHUB_OUTPUT: output,
            SCOPE_API: api,
            SCOPE_CALLS: calls,
            ...overrides,
          },
        },
      );
    };
    let result = await invoke('scope', []);
    assert.equal(result.status, 0, result.stderr);
    assert.match(await readFile(output, 'utf8'), /\ncoverage=true\n$/);
    assert.equal(
      JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include.length,
      20,
      'an initial commit needs complete verification',
    );
    await mkdir(path.join(directory, 'web/scripts'), { recursive: true });
    await writeFile(
      path.join(directory, 'web/scripts/release-metadata.js'),
      'export const fixture = true;\n',
    );
    const current = commit('web/scripts/release-metadata.js');
    result = await invoke('scope', [receipt(parent)]);
    assert.equal(result.status, 0, result.stderr);
    assert.match(await readFile(output, 'utf8'), /\ncoverage=false\n$/);
    assert.deepEqual(
      suites(JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include),
      ['frontend'],
    );
    const proof = JSON.parse(
      await readFile(path.join(directory, 'test-results/verification-scope.json'), 'utf8'),
    );
    assert.deepEqual(proof, {
      commit: current,
      parent,
      verifiedParentRun: 100,
      paths: ['web/scripts/release-metadata.js'],
      suites: ['frontend'],
    });
    result = await invoke('scope', [receipt(parent)], { SCOPE_API_ERROR: '1' });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include.length,
      20,
    );
    result = await invoke('scope', [{ ...receipt(parent), conclusion: 'failure' }]);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include.length,
      20,
    );
    result = await invoke('scope', [receipt(parent)], { GITHUB_REPOSITORY: 'attacker/fork' });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include.length,
      20,
    );
    result = await invoke('scope', null);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      JSON.parse((await readFile(output, 'utf8')).split('\n')[0].slice(7)).include.length,
      20,
    );
    result = await invoke('release', [receipt(current)]);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(await readFile(output, 'utf8'), `reuse=true\ncommit=${current}\n`);
    git(
      '-c',
      'user.name=Verification fixture',
      '-c',
      'user.email=fixture@example.invalid',
      '-c',
      'tag.gpgsign=false',
      'tag',
      '-a',
      'fixture-reference',
      '-m',
      'annotated fixture',
    );
    result = await invoke('release', [receipt(current)], {
      GITHUB_SHA: git('rev-parse', 'fixture-reference'),
    });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(await readFile(output, 'utf8'), `reuse=true\ncommit=${current}\n`);
    for (const [mode, records, overrides] of [
      ['release', [{ ...receipt(current), conclusion: 'failure' }], {}],
      ['release', [receipt(current)], { SCOPE_API_ERROR: '1' }],
      ['release', null, {}],
      ['release', [receipt(current)], { GITHUB_SHA: '0'.repeat(40) }],
      ['release', [receipt(current)], { GITHUB_SHA: `${current}\n` }],
      ['release', [receipt(current)], { GITHUB_OUTPUT: '' }],
      ['release', [receipt(current)], { GITHUB_REPOSITORY: 'attacker/fork' }],
      ['unknown', [], {}],
    ]) {
      assert.notEqual((await invoke(mode, records, overrides)).status, 0);
    }
    const fastClock = path.join(directory, 'fast-clock.mjs');
    await writeFile(
      fastClock,
      "import timers from 'node:timers/promises';\nimport { syncBuiltinESMExports } from 'node:module';\ntimers.setTimeout = async () => {};\nsyncBuiltinESMExports();\n",
    );
    result = await invoke('release', [], { NODE_OPTIONS: `--import=${fastClock}` });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(await readFile(output, 'utf8'), 'reuse=false\ncommit=\n');
    const requests = (await readFile(calls, 'utf8'))
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.ok(requests.length > 0);
    for (const args of requests) {
      assert.equal(args[0], 'api');
      assert.deepEqual(args.slice(1, 3), ['--hostname', 'github.com']);
      assert.match(
        args.at(-1),
        /^repos\/dj0rdj3\/piped\/actions\/workflows\/verify\.yml\/runs\?head_sha=[a-f0-9]{40}&event=push&branch=main&per_page=100$/,
      );
      assert.ok(!args.includes('--method'), 'verification lookup must remain read-only');
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
