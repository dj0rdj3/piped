import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import {
  mkdtemp,
  mkdir,
  readFile,
  writeFile,
  rm,
  symlink,
  readdir,
  truncate,
  rename,
} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';
import { coverageShards, expandCoverage, collectCoverage } from '../../scripts/coverage-shards.js';
import { fullVerificationMatrix } from '../../scripts/verification-scope.js';

const root = path.resolve('..');
const sha = '1234567890abcdef1234567890abcdef12345678';
const names = [
  'coverage-production',
  'coverage-development',
  'coverage-postgres',
  'coverage-mariadb',
  'coverage-mysql',
  'coverage-web',
];

test('coverage expands into exactly six isolated producers and preserves every other verification command', () => {
  const logical = fullVerificationMatrix();
  const execution = expandCoverage(logical);
  assert.equal(execution.length, 16);
  assert.deepEqual(
    execution.filter((item) => item.suite.startsWith('coverage-')).map((item) => item.suite),
    names,
  );
  assert.deepEqual(
    execution.filter((item) => !item.suite.startsWith('coverage-')),
    logical.filter((item) => item.suite !== 'coverage'),
  );
  assert.equal(
    coverageShards()
      .flatMap((item) => item.files)
      .filter((file) => file.endsWith('.out')).length,
    14,
  );
  for (const item of execution.filter((item) => item.suite.startsWith('coverage-'))) {
    assert.ok(item.coverage_paths.startsWith(`test-results/checked-${item.suite}.txt\n`));
    assert.doesNotMatch(item.command, /(?:-run|-skip|-short|--run)(?:=| )/);
  }
  assert.deepEqual(expandCoverage([{ suite: 'docs', command: 'site' }]), [
    { suite: 'docs', command: 'site' },
  ]);
  for (const invalid of [
    [],
    [{ suite: 'coverage', command: 'true' }],
    [{ suite: 'coverage-production', command: 'true' }],
    [logical[5], logical[5]],
  ]) {
    assert.throws(() => expandCoverage(invalid));
  }
});

test('the local and split recipes retain both full native profiles, all database profiles, SDK measurements and resource limits', () => {
  const dry = (args) =>
    execFileSync(
      'make',
      ['--no-print-directory', 'LOCAL_PARALLEL=0', '-n', '-o', 'frontend', ...args],
      {
        cwd: root,
        encoding: 'utf8',
      },
    );
  const native = dry(['coverage-production', 'coverage-development']);
  const lines = native.split('\n').filter((line) => line.startsWith('PIPED_RECOVERY_'));
  assert.equal(lines.length, 2);
  for (const [index, profile] of ['production', 'development'].entries()) {
    const line = lines[index];
    for (const name of ['recovery-dependencies', 'store-catalog', 'sdk-wasi']) {
      assert.ok(line.includes(`/test-results/coverage/${name}-${profile}.out`));
    }
    assert.ok(line.includes('CGO_ENABLED=0 go run ./scripts/test-go test '));
    assert.equal(line.includes('-tags development'), profile === 'development');
    for (const packages of [
      './bundled-plugins/...',
      './cmd/...',
      './internal/...',
      './pluginapi/...',
      './web',
      './tests/_go/internal/httpserver/integration',
    ]) {
      assert.ok(line.includes(` ${packages}`));
    }
    assert.doesNotMatch(line, / -(?:run|skip|short)(?:=| )/);
  }
  for (const [index, image] of ['postgres:18', 'mariadb:11.8', 'mysql:8.4'].entries()) {
    const command = coverageShards()[index + 2].command;
    const result = execFileSync(
      'make',
      [
        '--no-print-directory',
        'LOCAL_PARALLEL=0',
        '-n',
        '-o',
        'frontend',
        ...command.split(' ').slice(1),
      ],
      { cwd: root, encoding: 'utf8' },
    );
    assert.match(result, /--memory 2g --database-packages --parallel 1 /);
    assert.ok(result.trim().endsWith(image));
    assert.doesNotMatch(result, /--run /);
  }
  const complete = dry(['coverage-all']);
  assert.match(complete, /check-databases .*postgres:18 mariadb:11\.8 mysql:8\.4/);
  const merge = complete
    .split('\\\n')
    .join(' ')
    .split('\n')
    .find((line) => line.includes('coverage-go -require-complete'));
  for (const name of [
    'go-production.out',
    'go-development.out',
    'sdk-wasi-production.out',
    'sdk-wasi-development.out',
    'recovery-dependencies-production.out',
    'recovery-dependencies-development.out',
    'store-catalog-production.out',
    'store-catalog-development.out',
    'postgres-18-production.out',
    'postgres-18-development.out',
    'mariadb-11.8-production.out',
    'mariadb-11.8-development.out',
    'mysql-8.4-production.out',
    'mysql-8.4-development.out',
  ]) {
    assert.ok(merge.includes(name), name);
  }
  assert.match(complete, /npm --prefix web run test:coverage/);
});

async function fixture() {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-coverage-shards-'));
  const inputs = path.join(directory, 'inputs');
  const output = path.join(directory, 'output');
  await mkdir(inputs);
  for (const shard of coverageShards()) {
    const artifact = path.join(inputs, `coverage-${sha}-${shard.suite}`);
    await mkdir(artifact);
    await writeFile(path.join(artifact, `checked-${shard.suite}.txt`), `${sha}\n`);
    for (const file of shard.files) {
      const target = path.join(artifact, file);
      await mkdir(path.dirname(target), { recursive: true });
      let content = 'mode: set\napp/shared.go:1.1,2.1 1 1\n';
      if (file.endsWith('coverage-summary.json')) {
        content = JSON.stringify({ total: { lines: { total: 5, covered: 5, pct: 100 } } });
      } else if (file.endsWith('coverage-final.json')) {
        content = '{}';
      } else if (file.endsWith('.json')) {
        content = JSON.stringify([
          {
            image: shard.image,
            result: 'passed',
            database_packages_only: true,
            version: 'fixture version',
            digest: `${shard.image.split(':')[0]}@sha256:${'a'.repeat(64)}`,
            tests: '',
          },
        ]);
      }
      await writeFile(target, content);
    }
  }
  return { directory, inputs, output };
}

test(
  'collection preserves every profile and database result without allowing stale output reuse',
  { timeout: 60000 },
  async () => {
    const f = await fixture();
    try {
      await collectCoverage(f.inputs, f.output, sha, sha);
      const reports = JSON.parse(await readFile(path.join(f.output, 'databases.json'), 'utf8'));
      assert.deepEqual(
        reports.map((value) => value.image),
        ['postgres:18', 'mariadb:11.8', 'mysql:8.4'],
      );
      for (const shard of coverageShards()) {
        for (const file of shard.files) {
          assert.equal(
            await readFile(path.join(f.output, file.slice(9)), 'utf8'),
            await readFile(path.join(f.inputs, `coverage-${sha}-${shard.suite}`, file), 'utf8'),
          );
        }
      }
      const profiles = coverageShards()
        .flatMap((shard) => shard.files)
        .filter((file) => file.endsWith('.out'))
        .map((file) => path.join(f.output, file.slice(9)));
      const invoke = () =>
        spawnSync(
          'go',
          [
            'run',
            './scripts/coverage-go',
            '-require-complete',
            '-output',
            path.join(f.directory, 'merged.out'),
            ...profiles,
          ],
          {
            cwd: root,
            encoding: 'utf8',
            env: {
              ...process.env,
              PATH: `${path.join(root, '.tools/go/bin')}${path.delimiter}${process.env.PATH}`,
              CGO_ENABLED: '0',
              GOCACHE: path.join(root, '.cache/go-build'),
              GOPATH: path.join(root, '.cache/go'),
              GOMAXPROCS: '2',
              GOFLAGS: '-p=1',
            },
            timeout: 60000,
          },
        );
      let merged = invoke();
      assert.equal(merged.status, 0, merged.stderr);
      assert.match(
        await readFile(path.join(f.directory, 'merged.out'), 'utf8'),
        /app\/shared.go:1.1,2.1 1 1/,
      );
      await writeFile(
        path.join(f.output, 'sdk-wasi-production.out'),
        'mode: set\napp/shared.go:1.1,2.1 1 1\napp/wasi-only.go:1.1,2.1 1 0\n',
      );
      merged = invoke();
      assert.notEqual(
        merged.status,
        0,
        'an unloaded WASI source block must remain in the denominator',
      );
      assert.match(merged.stderr, /uncovered source block/);
      await assert.rejects(collectCoverage(f.inputs, f.output, sha, sha));
    } finally {
      await rm(f.directory, { recursive: true, force: true });
    }
  },
);

test('every missing shard or measured profile, unexpected file, symlink, empty input and foreign commit blocks collection', async () => {
  const cases = [
    ...names.map(
      (name) => async (f) =>
        rm(path.join(f.inputs, `coverage-${sha}-${name}`), { recursive: true }),
    ),
    ...coverageShards().flatMap((s) =>
      s.files.map(
        (file) => async (f) => rm(path.join(f.inputs, `coverage-${sha}-${s.suite}`, file)),
      ),
    ),
    async (f) => mkdir(path.join(f.inputs, 'foreign-artifact')),
    async (f) =>
      writeFile(path.join(f.inputs, `coverage-${sha}-coverage-production/extra`), 'extra'),
    async (f) =>
      writeFile(
        path.join(f.inputs, `coverage-${sha}-coverage-production/checked-coverage-production.txt`),
        `${'a'.repeat(40)}\n`,
      ),
    async (f) =>
      truncate(
        path.join(f.inputs, `coverage-${sha}-coverage-production/coverage/go-production.out`),
        0,
      ),
    async (f) =>
      truncate(
        path.join(f.inputs, `coverage-${sha}-coverage-production/coverage/go-production.out`),
        256 * 1024 * 1024 + 1,
      ),
    async (f) => {
      const file = path.join(
        f.inputs,
        `coverage-${sha}-coverage-production/coverage/go-production.out`,
      );
      await rm(file);
      await symlink('/etc/passwd', file);
    },
    async (f) => {
      const dir = path.join(f.inputs, `coverage-${sha}-coverage-production`);
      await rm(dir, { recursive: true });
      await symlink(f.directory, dir);
    },
  ];
  for (const mutate of cases) {
    const f = await fixture();
    try {
      await mutate(f);
      await assert.rejects(collectCoverage(f.inputs, f.output, sha, sha));
      await assert.rejects(readdir(f.output));
    } finally {
      await rm(f.directory, { recursive: true, force: true });
    }
  }
});

test('failed, filtered or substituted database checks and rounded frontend percentages cannot satisfy the gate', async () => {
  for (const replacement of [
    [],
    [{ image: 'postgres:18', result: 'failed' }],
    [{ image: 'mysql:8.4', result: 'passed' }],
    ...['result', 'database_packages_only', 'version', 'digest', 'tests'].map((key) => ({ key })),
  ]) {
    const f = await fixture();
    try {
      const file = path.join(
        f.inputs,
        `coverage-${sha}-coverage-postgres/coverage/databases/postgres-18.json`,
      );
      let data = replacement;
      if (replacement.key) {
        data = JSON.parse(await readFile(file, 'utf8'));
        data[0][replacement.key] = replacement.key === 'tests' ? 'OnlyOneTest' : null;
      }
      await writeFile(file, JSON.stringify(data));
      await assert.rejects(collectCoverage(f.inputs, f.output, sha, sha));
    } finally {
      await rm(f.directory, { recursive: true, force: true });
    }
  }
  const f = await fixture();
  try {
    await writeFile(
      path.join(f.inputs, `coverage-${sha}-coverage-web/coverage/web/coverage-summary.json`),
      JSON.stringify({ total: { lines: { covered: 9999, total: 10000, pct: 100 } } }),
    );
    await assert.rejects(collectCoverage(f.inputs, f.output, sha, sha));
    await assert.rejects(collectCoverage(f.inputs, f.output, `${sha}\n`, sha));
  } finally {
    await rm(f.directory, { recursive: true, force: true });
  }
});

test('the collection CLI binds checkout identity before accepting any artifact', async () => {
  const f = await fixture();
  try {
    const result = spawnSync(
      process.execPath,
      [path.join(root, 'web/scripts/coverage-shards-cli.mjs'), f.inputs],
      { cwd: root, encoding: 'utf8', env: { ...process.env, GITHUB_SHA: '0'.repeat(40) } },
    );
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /rev-parse|Command failed/);
    assert.notEqual(
      spawnSync(process.execPath, [path.join(root, 'web/scripts/coverage-shards-cli.mjs')], {
        cwd: root,
        encoding: 'utf8',
      }).status,
      0,
    );
    const environment = {
      ...process.env,
      GIT_CONFIG_GLOBAL: '/dev/null',
      GIT_CONFIG_NOSYSTEM: '1',
    };
    for (const name of [
      'GIT_DIR',
      'GIT_WORK_TREE',
      'GIT_INDEX_FILE',
      'GIT_OBJECT_DIRECTORY',
      'GIT_ALTERNATE_OBJECT_DIRECTORIES',
    ]) {
      delete environment[name];
    }
    const git = (...args) =>
      execFileSync('git', args, { cwd: f.directory, env: environment, encoding: 'utf8' }).trim();
    git('init', '--initial-branch=main', '--template=');
    await writeFile(path.join(f.directory, 'source.txt'), 'fixture');
    git('add', 'source.txt');
    git(
      '-c',
      'user.name=Coverage fixture',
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
    const actual = git('rev-parse', 'HEAD');
    for (const name of names) {
      const original = path.join(f.inputs, `coverage-${sha}-${name}`);
      await writeFile(path.join(original, `checked-${name}.txt`), `${actual}\n`);
      await rename(original, path.join(f.inputs, `coverage-${actual}-${name}`));
    }
    await mkdir(path.join(f.directory, 'test-results'));
    const valid = spawnSync(
      process.execPath,
      [path.join(root, 'web/scripts/coverage-shards-cli.mjs'), f.inputs],
      { cwd: f.directory, encoding: 'utf8', env: { ...environment, GITHUB_SHA: actual } },
    );
    assert.equal(valid.status, 0, valid.stderr);
    assert.ok(
      (await readdir(path.join(f.directory, 'test-results/coverage'))).includes('databases.json'),
    );
    git(
      '-c',
      'user.name=Coverage fixture',
      '-c',
      'user.email=fixture@example.invalid',
      '-c',
      'tag.gpgsign=false',
      'tag',
      '-a',
      'fixture-tag',
      '-m',
      'fixture tag',
    );
    const tag = git('rev-parse', 'refs/tags/fixture-tag');
    assert.notEqual(tag, actual);
    for (const name of names) {
      await rename(
        path.join(f.inputs, `coverage-${actual}-${name}`),
        path.join(f.inputs, `coverage-${tag}-${name}`),
      );
    }
    await rm(path.join(f.directory, 'test-results/coverage'), { recursive: true });
    const tagged = spawnSync(
      process.execPath,
      [path.join(root, 'web/scripts/coverage-shards-cli.mjs'), f.inputs],
      { cwd: f.directory, encoding: 'utf8', env: { ...environment, GITHUB_SHA: tag } },
    );
    assert.equal(tagged.status, 0, tagged.stderr);
  } finally {
    await rm(f.directory, { recursive: true, force: true });
  }
});
