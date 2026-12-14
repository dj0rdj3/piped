import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';
import { expandCoverage } from '../../scripts/coverage-shards.js';
import { expandRace, raceFlags, racePackages } from '../../scripts/race-shards.js';
import { fullVerificationMatrix } from '../../scripts/verification-scope.js';

const root = path.resolve('..');
const parts = ['store', 'plugins-recovery', 'remaining'];

test('both complete race profiles expand to six mandatory jobs while every other command stays unchanged', () => {
  const logical = expandCoverage(fullVerificationMatrix());
  const execution = expandRace(logical);
  assert.equal(execution.length, 20);
  assert.deepEqual(
    execution.filter((item) => item.suite.startsWith('race-')),
    [
      {
        suite: 'race-production-store',
        command: 'make test-race-shard RACE_PROFILE=production RACE_SHARD=store',
      },
      {
        suite: 'race-production-plugins-recovery',
        command: 'make test-race-shard RACE_PROFILE=production RACE_SHARD=plugins-recovery',
      },
      {
        suite: 'race-production-remaining',
        command: 'make test-race-shard RACE_PROFILE=production RACE_SHARD=remaining',
      },
      {
        suite: 'race-development-store',
        command: 'make test-race-shard RACE_PROFILE=development RACE_SHARD=store',
      },
      {
        suite: 'race-development-plugins-recovery',
        command: 'make test-race-shard RACE_PROFILE=development RACE_SHARD=plugins-recovery',
      },
      {
        suite: 'race-development-remaining',
        command: 'make test-race-shard RACE_PROFILE=development RACE_SHARD=remaining',
      },
    ],
  );
  assert.deepEqual(
    execution.filter((item) => !item.suite.startsWith('race-')),
    logical.filter((item) => !item.suite.startsWith('race-')),
  );
  assert.deepEqual(expandRace([{ suite: 'docs', command: 'site' }]), [
    { suite: 'docs', command: 'site' },
  ]);
  for (const invalid of [
    [],
    [{ suite: 'race-production', command: 'true' }],
    [{ suite: 'race-development', command: 'true' }],
    [
      { suite: 'race-production', command: 'make test-race-production' },
      { suite: 'race-production', command: 'make test-race-production' },
    ],
    [{ suite: 'race-development-store', command: 'true' }],
  ]) {
    assert.throws(() => expandRace(invalid));
  }
});

test('package partitions cover every discovered package exactly once, including future and nested packages', () => {
  const packages = [
    'piped/internal/store',
    'piped/internal/plugins',
    'piped/internal/recovery',
    'piped/internal/update',
    'piped/internal/store/newfeature',
    'piped/internal/newfeature',
    'piped/cmd/piped',
  ];
  assert.deepEqual(racePackages(packages, 'store'), ['piped/internal/store']);
  assert.deepEqual(racePackages(packages, 'plugins-recovery'), [
    'piped/internal/plugins',
    'piped/internal/recovery',
  ]);
  assert.deepEqual(racePackages(packages, 'remaining'), [
    'piped/internal/update',
    'piped/internal/store/newfeature',
    'piped/internal/newfeature',
    'piped/cmd/piped',
  ]);
  assert.deepEqual(
    parts.flatMap((part) => racePackages(packages, part)).sort(),
    [...packages].sort(),
  );
  assert.deepEqual(raceFlags('production', 'store'), ['-race']);
  assert.deepEqual(raceFlags('development', 'remaining'), ['-race', '-tags', 'development']);
  for (const invalid of [
    [],
    [...packages, packages[0]],
    packages.filter((name) => name !== 'piped/internal/store'),
    ['piped/internal/store', 'piped/internal/plugins'],
    packages.filter(
      (name) => !['piped/internal/plugins', 'piped/internal/recovery'].includes(name),
    ),
    [...packages, '-run=Nothing'],
    [...packages, 'piped/internal/newfeature\n'],
    [...packages, 'foreign/internal/store'],
  ]) {
    assert.throws(() => racePackages(invalid, 'remaining'));
  }
  assert.throws(() => racePackages(packages, '../escape'));
  assert.throws(() => raceFlags('production\n', 'store'));
  assert.throws(() => raceFlags('development', 'remaining\n'));
});

test('each split Make recipe passes the same complete package patterns as the unchanged full race targets', () => {
  const dry = (...args) =>
    execFileSync(
      'make',
      ['--no-print-directory', 'LOCAL_PARALLEL=0', '-n', '-o', 'frontend', ...args],
      {
        cwd: root,
        encoding: 'utf8',
      },
    );
  const full = dry('test-race-production')
    .split('\n')
    .find((line) => line.startsWith('CGO_ENABLED=1 '));
  const patterns = full.slice(full.indexOf('-timeout=30m ') + '-timeout=30m '.length).trim();
  for (const profile of ['production', 'development']) {
    for (const part of parts) {
      const split = dry('test-race-shard', `RACE_PROFILE=${profile}`, `RACE_SHARD=${part}`);
      assert.ok(split.trim().endsWith(`"${profile}" "${part}" ${patterns}`));
      assert.match(split, /^CGO_ENABLED=1 node web\/scripts\/race-shards-cli\.mjs/m);
      assert.doesNotMatch(split, / -(?:run|skip|short|parallel)(?:=| )/);
    }
  }
});

async function fixture() {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-race-shards-'));
  const put = async (name, text) => {
    const file = path.join(directory, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, text);
  };
  await put('go.mod', 'module piped\n\ngo 1.27.5\n');
  await put(
    'scripts/test-go/main.go',
    await readFile(path.join(root, 'scripts/test-go/main.go'), 'utf8'),
  );
  await put(
    'internal/config/config.go',
    'package config\nfunc IsRuntimeSetting(string) bool { return false }\n',
  );
  for (const name of [
    'store',
    'plugins',
    'recovery',
    'future',
    'store/nested',
    'developmentonly',
    'raceonly',
    'cgoonly',
  ]) {
    const tag = { developmentonly: 'development', raceonly: 'race', cgoonly: 'cgo' }[name];
    const build = tag ? `//go:build ${tag}\n\n` : '';
    await put(`internal/${name}/source.go`, `${build}package fixture\nconst privateValue = 7\n`);
    const label = name.replace('/', '-');
    await put(
      `tests/_go/internal/${name}/source_test.go`,
      `${build}package fixture

import (
    "os"
    "path/filepath"
    "testing"
)

func TestMain(m *testing.M) {
    code := m.Run()
    file := filepath.Join(os.Getenv("RACE_OBSERVATIONS"), "${label}-main")
    if err := os.WriteFile(file, []byte("passed"), 0600); err != nil {
        println(err.Error())
        os.Exit(2)
    }
    os.Exit(code)
}

func TestFirst(t *testing.T) {
    if privateValue != 7 {
        t.Fatal("private overlay missing")
    }
    record(t, "first")
}

func TestSecond(t *testing.T) {
    t.Run("nested", func(t *testing.T) { record(t, "second") })
}

func FuzzCorpus(f *testing.F) {
    f.Add("one")
    f.Add("two")
    f.Fuzz(func(t *testing.T, value string) { record(t, "seed-"+value) })
}

func record(t *testing.T, name string) {
    t.Helper()
    file := filepath.Join(os.Getenv("RACE_OBSERVATIONS"), "${label}-"+name)
    if err := os.WriteFile(file, []byte("passed"), 0600); err != nil {
        t.Fatal(err)
    }
}
`,
    );
  }
  await mkdir(path.join(directory, 'observations'));
  const env = {
    ...process.env,
    PATH: `${path.join(root, '.tools/go/bin')}${path.delimiter}${process.env.PATH}`,
    CGO_ENABLED: '1',
    GOCACHE: path.join(root, '.cache/go-build'),
    GOPATH: path.join(root, '.cache/go'),
    GOMAXPROCS: '2',
    GOMEMLIMIT: '768MiB',
    GOFLAGS: '-p=1',
    RACE_OBSERVATIONS: path.join(directory, 'observations'),
  };
  delete env.GORACE;
  const invoke = (profile, part, patterns = ['./internal/...'], overrides = {}) =>
    spawnSync(
      process.execPath,
      [path.join(root, 'web/scripts/race-shards-cli.mjs'), profile, part, ...patterns],
      {
        cwd: directory,
        env: { ...env, ...overrides },
        encoding: 'utf8',
        timeout: 120000,
        maxBuffer: 4 * 1024 * 1024,
      },
    );
  return { directory, put, invoke };
}

test(
  'real Go execution preserves private tests, TestMain, subtests and build-tagged inventory in every shard',
  { timeout: 180000 },
  async () => {
    const f = await fixture();
    try {
      const common = [
        'piped/internal/cgoonly',
        'piped/internal/config',
        'piped/internal/future',
        'piped/internal/plugins',
        'piped/internal/recovery',
        'piped/internal/raceonly',
        'piped/internal/store',
        'piped/internal/store/nested',
      ];
      for (const profile of ['production', 'development']) {
        const executed = [];
        for (const part of parts) {
          await rm(path.join(f.directory, 'observations'), { recursive: true });
          await mkdir(path.join(f.directory, 'observations'));
          const result = f.invoke(profile, part);
          assert.equal(result.error, undefined);
          assert.equal(result.status, 0, result.stderr + result.stdout);
          const report = JSON.parse(
            await readFile(
              path.join(f.directory, `test-results/race-${profile}-${part}.json`),
              'utf8',
            ),
          );
          assert.equal(report.result, 'passed');
          assert.equal(report.profile, profile);
          assert.equal(report.part, part);
          assert.deepEqual(
            report.inventory.sort(),
            [
              ...common,
              ...(profile === 'development' ? ['piped/internal/developmentonly'] : []),
            ].sort(),
          );
          const selected =
            part === 'store'
              ? ['store']
              : part === 'plugins-recovery'
                ? ['plugins', 'recovery']
                : [
                    'cgoonly',
                    'config',
                    'future',
                    'raceonly',
                    'store/nested',
                    ...(profile === 'development' ? ['developmentonly'] : []),
                  ];
          assert.deepEqual(
            report.packages.sort(),
            selected.map((name) => `piped/internal/${name}`).sort(),
          );
          executed.push(...report.packages);
          assert.deepEqual(
            (await readdir(path.join(f.directory, 'observations'))).sort(),
            selected
              .filter((name) => name !== 'config')
              .flatMap((name) => [
                `${name.replace('/', '-')}-first`,
                `${name.replace('/', '-')}-second`,
                `${name.replace('/', '-')}-main`,
                `${name.replace('/', '-')}-seed-one`,
                `${name.replace('/', '-')}-seed-two`,
              ])
              .sort(),
          );
        }
        assert.deepEqual(
          executed.sort(),
          [
            ...common,
            ...(profile === 'development' ? ['piped/internal/developmentonly'] : []),
          ].sort(),
        );
      }
      for (const [profile, part, patterns, overrides] of [
        ['invalid', 'store', ['./internal/...'], {}],
        ['production', '../escape', ['./internal/...'], {}],
        ['production', 'store', [], {}],
        ['production', 'store', ['./internal/...'], { CGO_ENABLED: '0' }],
        ['production', 'store', ['./nonexistent'], {}],
      ]) {
        const result = f.invoke(profile, part, patterns, overrides);
        assert.equal(result.error, undefined);
        assert.notEqual(result.status, 0);
      }
      await assert.rejects(
        readFile(path.join(f.directory, 'test-results/race-production-store.json')),
      );
    } finally {
      await rm(f.directory, { recursive: true, force: true });
    }
  },
);

test(
  'a real race finding fails the shard and removes an earlier success report',
  { timeout: 120000 },
  async () => {
    const f = await fixture();
    try {
      await f.put('test-results/race-production-store.json', '{"result":"passed"}\n');
      await f.put(
        'tests/_go/internal/store/race_test.go',
        `package fixture
import "testing"
func TestActualDataRace(t *testing.T) {
    shared := 0
    done := make(chan bool)
    go func() { shared = 1; done <- true }()
    shared = 2
    <-done
    if shared == 0 { t.Fatal("writes did not execute") }
}
`,
      );
      const result = f.invoke('production', 'store');
      assert.equal(result.error, undefined);
      assert.notEqual(result.status, 0);
      assert.match(result.stdout + result.stderr, /WARNING: DATA RACE/);
      await assert.rejects(
        readFile(path.join(f.directory, 'test-results/race-production-store.json')),
      );
    } finally {
      await rm(f.directory, { recursive: true, force: true });
    }
  },
);
