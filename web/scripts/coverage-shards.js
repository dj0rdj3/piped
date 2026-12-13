import assert from 'node:assert/strict';
import { copyFile, lstat, mkdir, readFile, readdir, writeFile } from 'node:fs/promises';
import path from 'node:path';

export function coverageShards() {
  const shards = ['production', 'development'].map((profile) => ({
    suite: `coverage-${profile}`,
    command: `make coverage-${profile}`,
    files: [
      `coverage/go-${profile}.out`,
      `coverage/sdk-wasi-${profile}.out`,
      `coverage/recovery-dependencies-${profile}.out`,
      `coverage/store-catalog-${profile}.out`,
    ],
  }));
  for (const [family, image] of [
    ['postgres', 'postgres:18'],
    ['mariadb', 'mariadb:11.8'],
    ['mysql', 'mysql:8.4'],
  ]) {
    const name = image.replace(':', '-');
    shards.push({
      suite: `coverage-${family}`,
      command: `make coverage-databases DATABASE_COVERAGE_IMAGES=${image} DATABASE_COVERAGE_REPORT=test-results/coverage/databases/${name}.json`,
      files: [
        `coverage/databases/${name}-production.out`,
        `coverage/databases/${name}-development.out`,
        `coverage/databases/${name}.json`,
      ],
      image,
    });
  }
  shards.push({
    suite: 'coverage-web',
    command: 'make coverage-frontend',
    files: ['coverage/web/coverage-summary.json', 'coverage/web/coverage-final.json'],
  });
  return shards;
}

export function expandCoverage(matrix) {
  assert.ok(matrix.length > 0);
  const coverage = matrix.filter((item) => item.suite === 'coverage');
  assert.ok(coverage.length <= 1);
  assert.ok(matrix.every((item) => !item.suite.startsWith('coverage-')));
  if (coverage.length) {
    assert.equal(coverage[0].command, 'make coverage-all');
  }
  return matrix.flatMap((item) =>
    item.suite !== 'coverage'
      ? [item]
      : coverageShards().map((shard) => ({
          suite: shard.suite,
          command: shard.command,
          coverage_paths: [
            `test-results/checked-${shard.suite}.txt`,
            ...shard.files.map((file) => `test-results/${file}`),
          ].join('\n'),
        })),
  );
}

async function filesUnder(directory, prefix = '') {
  assert.ok(
    (await lstat(directory)).isDirectory(),
    'coverage artifact must be a regular directory',
  );
  const files = [];
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    const name = path.join(prefix, entry.name);
    if (entry.isDirectory()) {
      files.push(...(await filesUnder(path.join(directory, entry.name), name)));
    } else {
      assert.ok(
        entry.isFile(),
        'coverage artifacts cannot contain symbolic links or special files',
      );
      files.push(name);
    }
  }
  return files.sort();
}

export async function collectCoverage(directory, output, artifactSHA, commit) {
  for (const sha of [artifactSHA, commit]) {
    assert.match(sha, /^[a-f0-9]{40}$(?![\s\S])/);
  }
  const shards = coverageShards();
  const expected = shards.map((item) => `coverage-${artifactSHA}-${item.suite}`).sort();
  assert.deepEqual(
    (await readdir(directory)).sort(),
    expected,
    'missing or unexpected coverage shard',
  );
  const copies = [];
  const databases = [];
  for (const shard of shards) {
    const root = path.join(directory, `coverage-${artifactSHA}-${shard.suite}`);
    const checked = `checked-${shard.suite}.txt`;
    assert.deepEqual(
      await filesUnder(root),
      [checked, ...shard.files].sort(),
      'incomplete or unexpected coverage files',
    );
    const marker = await readBounded(path.join(root, checked), 41);
    assert.equal(marker, `${commit}\n`, 'coverage was measured on another commit');
    for (const file of shard.files) {
      const source = path.join(root, file);
      await boundedFile(source, 256 * 1024 * 1024);
      copies.push([source, path.join(output, file.slice('coverage/'.length))]);
    }
    if (shard.image) {
      const report = JSON.parse(await readBounded(path.join(root, shard.files.at(-1)), 16384));
      assert.ok(Array.isArray(report) && report.length === 1);
      const [result] = report;
      assert.equal(result.image, shard.image);
      assert.equal(result.result, 'passed');
      assert.equal(result.database_packages_only, true);
      assert.ok(
        result.tests === undefined || result.tests === '',
        'coverage cannot use a filtered database test run',
      );
      assert.ok(typeof result.version === 'string' && result.version.length > 0);
      const family = shard.image.split(':')[0];
      assert.match(
        result.digest,
        new RegExp(`^(?:docker\\.io/library/)?${family}@sha256:[a-f0-9]{64}$(?![\\s\\S])`),
      );
      databases.push(result);
    }
    if (shard.suite === 'coverage-web') {
      const summary = JSON.parse(
        await readBounded(path.join(root, shard.files[0]), 8 * 1024 * 1024),
      );
      const { total, covered } = summary.total.lines;
      assert.ok(
        Number.isSafeInteger(total) && total > 0 && total === covered,
        'frontend line coverage must be 100%',
      );
    }
  }
  await mkdir(output);
  for (const [source, destination] of copies) {
    await mkdir(path.dirname(destination), { recursive: true });
    await copyFile(source, destination);
  }
  await writeFile(path.join(output, 'databases.json'), `${JSON.stringify(databases, null, 2)}\n`, {
    flag: 'wx',
  });
}

async function boundedFile(file, limit) {
  const info = await lstat(file);
  assert.ok(
    info.isFile() && info.size > 0 && info.size <= limit,
    'coverage input must be a bounded regular file',
  );
}

async function readBounded(file, limit) {
  await boundedFile(file, limit);
  return readFile(file, 'utf8');
}
