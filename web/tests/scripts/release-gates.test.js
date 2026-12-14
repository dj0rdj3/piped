import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { lstat, readFile } from 'node:fs/promises';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { runInNewContext } from 'node:vm';
import { format } from 'prettier';
import { test } from 'vitest';
import { fullVerificationMatrix } from '../../scripts/verification-scope.js';

const root = path.resolve('..');
const workflow = (name) => readFile(path.join(root, '.github/workflows', name), 'utf8');

test('both complete race profiles retain a bounded budget without filtering cases', () => {
  const result = spawnSync(
    'make',
    ['--no-print-directory', 'LOCAL_PARALLEL=0', '-n', '-o', 'frontend', 'test'],
    {
      cwd: root,
      env: process.env,
      encoding: 'utf8',
    },
  );
  assert.equal(result.status, 0, result.stderr);
  const commands = result.stdout.split('\n').filter((line) => line.startsWith('CGO_ENABLED=1 '));
  assert.equal(commands.length, 2);
  assert.equal(commands.filter((line) => line.includes('-tags development')).length, 1);
  for (const command of commands) {
    assert.match(command, / -race -timeout=30m /);
    assert.doesNotMatch(command, / -(?:run|skip|list)(?:=| )/);
    for (const packages of [
      './bundled-plugins/...',
      './cmd/...',
      './internal/...',
      './pluginapi/...',
      './web',
    ]) {
      assert.ok(command.includes(` ${packages}`), `race coverage omits ${packages}`);
    }
  }
});

test('complete coverage collects and requires unchanged-source dependency fixture profiles', () => {
  const result = spawnSync(
    'make',
    ['--no-print-directory', 'LOCAL_PARALLEL=0', '-n', '-o', 'frontend', 'coverage-all'],
    {
      cwd: root,
      env: process.env,
      encoding: 'utf8',
    },
  );
  assert.equal(result.status, 0, result.stderr);
  const commands = result.stdout.replace(/\\\n[\t ]*/g, ' ').split('\n');
  const profiles = [
    'recovery-dependencies-production.out',
    'recovery-dependencies-development.out',
    'store-catalog-production.out',
    'store-catalog-development.out',
  ];
  for (const profile of profiles) {
    const variable = profile.startsWith('recovery-')
      ? 'PIPED_RECOVERY_DEPENDENCY_COVERAGE_PROFILE'
      : 'PIPED_STORE_CATALOG_COVERAGE_PROFILE';
    const collection = commands.find((line) =>
      line.includes(`${variable}=${root}/test-results/coverage/${profile} `),
    );
    assert.ok(collection, `missing dependency collection: ${profile}`);
    assert.ok(collection.includes(' test '), 'profile must come from an actual test run');
    assert.ok(collection.includes('-coverpkg='), 'source must be instrumented');
    assert.equal(collection.includes('-tags development'), profile.includes('-development.'));
  }
  const complete = commands.find((line) => line.includes('coverage-go -require-complete '));
  assert.ok(complete, 'strict coverage gate is missing');
  for (const profile of profiles) {
    assert.ok(complete.includes(`test-results/coverage/${profile}`), `gate omits ${profile}`);
  }
});

test('database verification preserves its memory bound and permits explicit package parallelism', () => {
  for (const target of ['coverage-all', 'check-databases']) {
    for (const requested of [undefined, '2']) {
      const environment = { ...process.env };
      delete environment.DATABASE_TEST_PARALLELISM;
      if (requested) {
        environment.DATABASE_TEST_PARALLELISM = requested;
      }
      const result = spawnSync(
        'make',
        [
          '--no-print-directory',
          'LOCAL_PARALLEL=0',
          '-n',
          '-o',
          'frontend',
          '-o',
          'coverage',
          target,
        ],
        { cwd: root, env: environment, encoding: 'utf8' },
      );
      assert.equal(result.status, 0, result.stderr);
      const command = result.stdout
        .split('\n')
        .find((line) => line.startsWith('go run ./scripts/check-databases '));
      assert.ok(command, 'database verification command is missing');
      assert.match(command, /--memory 2g(?: |$)/);
      assert.equal(command.match(/--parallel ([^ ]+)(?: |$)/)?.[1], requested || '1');
    }
  }
});

function job(source, name) {
  const match = source.match(
    new RegExp(`^  ${name}:\\n([\\s\\S]*?)(?=^  [a-z]+:|$(?![\\s\\S]))`, 'm'),
  );
  assert.ok(match, `missing workflow job ${name}`);
  return match[1];
}

function assertReleaseGate(release, verification, matrix = fullVerificationMatrix()) {
  const publishing = job(release, 'release');
  const build = job(release, 'build');
  const images = job(release, 'images');
  const lookup = job(release, 'verification');
  const fallback = job(release, 'verify');
  assert.match(lookup, /actions: read/);
  assert.doesNotMatch(lookup, /(?:contents|actions|packages): write/);
  assert.match(lookup, /run: node web\/scripts\/verification-scope-cli\.mjs release/);
  assert.match(lookup, /ref: \$\{\{ github\.sha \}\}/);
  assert.match(lookup, /reuse: \$\{\{ steps\.lookup\.outputs\.reuse \}\}/);
  assert.match(lookup, /commit: \$\{\{ steps\.lookup\.outputs\.commit \}\}/);
  assert.match(fallback, /^ {4}needs: verification$/m);
  assert.match(fallback, /if: \$\{\{ needs\.verification\.outputs\.reuse != 'true' \}\}/);
  assert.match(fallback, /^ {4}uses: \.\/\.github\/workflows\/verify\.yml$/m);
  assert.match(build, /^ {4}needs: \[verification, verify\]$/m);
  assert.match(publishing, /^ {4}needs: \[verification, verify, build\]$/m);
  assert.match(images, /^ {4}needs: release$/m);
  assert.match(images, /^ {4}if: \$\{\{ always\(\) && needs\.release\.result == 'success' \}\}$/m);
  assert.ok(
    build.includes(
      "if: ${{ always() && needs.verification.result == 'success' && (needs.verification.outputs.reuse == 'true' || needs.verify.result == 'success') }}",
    ),
  );
  assert.match(
    build,
    /VERIFIED_SHA: \$\{\{ needs\.verification\.outputs\.commit \|\| needs\.verify\.outputs\.commit \}\}/,
  );
  assert.ok(
    publishing.includes(
      "if: ${{ always() && needs.build.result == 'success' && needs.verification.result == 'success' && (needs.verification.outputs.reuse == 'true' || needs.verify.result == 'success') }}",
    ),
  );
  assert.match(
    publishing,
    /VERIFIED_SHA: \$\{\{ needs\.verification\.outputs\.commit \|\| needs\.verify\.outputs\.commit \}\}/,
  );
  assert.ok(
    publishing.indexOf('Require successful verification of this exact commit') <
      publishing.indexOf("Download this run's immutable prepared artifact"),
  );
  assert.match(build, /run: node web\/scripts\/release-artifacts-cli\.mjs prepare dist/);
  assert.match(
    build,
    /docker buildx bake --file release\.bake\.hcl --metadata-file dist\/bake-metadata\.json release/,
  );
  assert.equal((build.match(/docker buildx bake /g) || []).length, 1);
  assert.doesNotMatch(publishing, /docker buildx (?:build|bake)|go build|--target /);
  assert.match(build, /artifact: \$\{\{ steps\.prepared\.outputs\.artifact-id \}\}/);
  assert.match(build, /attempt: \$\{\{ github\.run_attempt \}\}/);
  assert.match(build, /if-no-files-found: error/);
  assert.match(build, /subject-path: dist\/prepared\/build-receipt\.json/);
  for (const binding of [
    'artifact-ids: ${{ needs.build.outputs.artifact }}',
    'run-id: ${{ github.run_id }}',
    'repository: dj0rdj3/piped',
    'digest-mismatch: error',
    'BUILD_ATTEMPT: ${{ needs.build.outputs.attempt }}',
  ]) {
    assert.ok(publishing.includes(binding), binding);
  }
  const authenticate = publishing.indexOf(
    'run: node web/scripts/release-artifacts-cli.mjs verify dist/prepared',
  );
  const freshness = publishing.indexOf(
    'run: node web/scripts/release-artifacts-cli.mjs freshness dist/prepared',
  );
  const signing = publishing.indexOf('name: Attest the exact release manifest');
  const publish = publishing.indexOf('name: Publish the GitHub release');
  assert.ok(
    authenticate >= 0 && authenticate < freshness && freshness < signing && signing < publish,
  );
  assert.equal(
    (publishing.match(/if: \$\{\{ steps\.prepared\.outputs\.rescan == 'true' \}\}/g) || []).length,
    2,
  );
  assert.match(publishing, /-show=version -mode=binary "dist\/prepared\/piped-\$architecture"/);
  assert.match(images, /RELEASE_IMAGE: \$\{\{ needs\.release\.outputs\.image \}\}/);
  assert.match(verification, /^ {2}pull_request:$/m);
  assert.match(verification, /^ {2}workflow_call:$/m);
  assert.match(verification, /^ {4}branches: \[main\]$/m);
  const prepare = job(verification, 'prepare');
  const checks = job(verification, 'checks');
  const suites = job(verification, 'suites');
  assert.match(prepare, /fetch-depth: 2/);
  assert.match(prepare, /run: node web\/scripts\/verification-scope-cli\.mjs scope/);
  assert.match(prepare, /path: test-results\/verification-scope\.json/);
  assert.match(prepare, /if-no-files-found: ignore/);
  assert.match(prepare, /matrix: \$\{\{ steps\.scope\.outputs\.matrix \}\}/);
  assert.match(suites, /^ {4}needs: prepare$/m);
  assert.match(suites, /matrix: \$\{\{ fromJSON\(needs\.prepare\.outputs\.matrix\) \}\}/);
  assert.match(suites, /fail-fast: false/);
  assert.match(suites, /^ {6}max-parallel: 20$/m);
  assert.match(suites, /^ {4}runs-on: ubuntu-24\.04$/m);
  assert.match(suites, /timeout-minutes: 120/);
  assert.match(suites, /run: \$\{\{ matrix\.command \}\}/);
  assert.match(
    suites,
    /name: Run the required suite\n {8}env:\n {10}PIPED_TEST_FILE_STREAM_DIRECTORY: \/dev\/shm\n {8}run: \$\{\{ matrix\.command \}\}/,
  );
  assert.match(suites, /run: make frontend\n/);
  assert.match(suites, /test-results\/race-\*\.json/);
  assert.match(checks, /^ {4}needs: \[prepare, suites, coverage\]$/m);
  assert.match(checks, /^ {4}if: \$\{\{ always\(\) \}\}$/m);
  assert.match(checks, /SUITES_RESULT: \$\{\{ needs\.suites\.result \}\}/);
  assert.match(checks, /PREPARE_RESULT: \$\{\{ needs\.prepare\.result \}\}/);
  assert.ok(
    checks.includes('run: test "$SUITES_RESULT" = success && test "$PREPARE_RESULT" = success'),
  );
  assert.match(checks, /ref: \$\{\{ github\.sha \}\}/);
  assert.match(checks, /persist-credentials: false/);
  for (const command of [
    'make check-static test-frontend',
    'make test-production',
    'make test-development',
    'make test-race-production',
    'make test-race-development',
    'make coverage-all',
    'make check-plugin-browser',
    'make check-update-integration',
    'make check-capacity',
    'make build build-dev lint-docker',
    'npm --prefix web run site:build',
    'make check-install',
  ]) {
    assert.ok(
      matrix.flatMap((item) => item.command.split(' && ')).includes(command),
      `required check missing: ${command}`,
    );
  }
  const coverage = job(verification, 'coverage');
  assert.match(coverage, /^ {4}needs: \[prepare, suites\]$/m);
  assert.ok(
    coverage.includes(
      "needs.suites.result == 'success' && needs.prepare.outputs.coverage == 'true'",
    ),
  );
  assert.match(coverage, /pattern: coverage-\$\{\{ github\.sha \}\}-coverage-\*/);
  assert.match(coverage, /merge-multiple: false/);
  assert.match(coverage, /digest-mismatch: error/);
  assert.doesNotMatch(coverage, /run-id:|repository:|github-token:/);
  assert.match(
    coverage,
    /node web\/scripts\/coverage-shards-cli\.mjs test-results\/coverage-shards/,
  );
  assert.match(coverage, /make coverage-merge\n {10}node web\/scripts\/check-coverage\.mjs/);
  assert.match(suites, /name: coverage-\$\{\{ github\.sha \}\}-\$\{\{ matrix\.suite \}\}/);
  assert.match(suites, /path: \$\{\{ matrix\.coverage_paths \}\}/);
  assert.match(suites, /overwrite: true/);
  assert.match(checks, /COVERAGE_REQUIRED: \$\{\{ needs\.prepare\.outputs\.coverage \}\}/);
  assert.match(checks, /COVERAGE_RESULT: \$\{\{ needs\.coverage\.result \}\}/);
  assert.match(checks, /true:success\|false:skipped\) ;;/);
  assert.match(checks, /commit: \$\{\{ steps\.verified\.outputs\.commit \}\}/);
  assert.match(verification, /value: \$\{\{ jobs\.checks\.outputs\.commit \}\}/);
  assert.match(suites, /retention-days: 14/);
  assert.match(suites, /if-no-files-found: ignore/);
  assert.match(
    suites,
    /name: verification-\$\{\{ matrix\.suite \}\}-\$\{\{ github\.sha \}\}-\$\{\{ github\.run_attempt \}\}/,
  );
  assert.doesNotMatch(
    verification,
    /(?:secrets:|pull_request_target:|continue-on-error:|permissions:[^\n]+write)/,
  );
  assert.deepEqual(
    [...suites.matchAll(/^ {8}if: (.+)$/gm)].map((entry) => entry[1]),
    ["${{ success() && startsWith(matrix.suite, 'coverage-') }}", '${{ always() }}'],
  );
  assert.doesNotMatch(suites, /^ {4}if:/m);
  assert.doesNotMatch(checks, /^ {8}if:/m);
  assert.match(verification, /permissions:\n {2}contents: read\n {2}actions: read\n/);
  for (const source of [release, verification]) {
    assert.doesNotMatch(source, /continue-on-error:/);
    for (const action of source.matchAll(/^\s+uses: ([^\n]+)$/gm)) {
      assert.ok(
        action[1].startsWith('./.github/workflows/') ||
          /^[\w/-]+@[a-f0-9]{40}(?: #.*)?$/.test(action[1]),
        'actions must use immutable commits',
      );
    }
  }
}

test('release publication requires scoped verification of the same commit and retains bounded reports', async () => {
  const release = await workflow('release.yml');
  const verification = await workflow('verify.yml');
  // The approved formatter supplies YAML syntax validation without another parser dependency.
  await format(release, { parser: 'yaml' });
  await format(verification, { parser: 'yaml' });
  assertReleaseGate(release, verification);
  for (const replacement of [
    ['needs: [prepare, suites, coverage]', 'needs: []'],
    ['test "$SUITES_RESULT" = success', 'true'],
    ['test "$PREPARE_RESULT" = success', 'true'],
    ['fail-fast: false', 'fail-fast: true'],
    ['max-parallel: 20', 'max-parallel: 3'],
    ['max-parallel: 20', 'max-parallel: 21'],
    [
      'name: Verify ${{ matrix.suite }}\n    runs-on: ubuntu-24.04',
      'name: Verify ${{ matrix.suite }}\n    runs-on: ubuntu-24.04-large',
    ],
    ['if-no-files-found: ignore', 'if-no-files-found: error'],
  ]) {
    assert.throws(() => assertReleaseGate(release, verification.replace(...replacement)));
  }
  for (const target of fullVerificationMatrix()) {
    assert.throws(() =>
      assertReleaseGate(
        release,
        verification,
        fullVerificationMatrix().filter((item) => item.suite !== target.suite),
      ),
    );
  }
  for (const replacement of [
    ['needs: [verification, verify, build]', 'needs: []'],
    ["needs.build.result == 'success'", 'true'],
    ["needs.verification.result == 'success'", 'true'],
    ["needs.verify.result == 'success'", 'true'],
    ['needs.verification.outputs.commit || needs.verify.outputs.commit', 'github.sha'],
    ['digest-mismatch: error', 'digest-mismatch: warn'],
    ['artifact-ids: ${{ needs.build.outputs.artifact }}', 'artifact-ids: 1'],
    ['run-id: ${{ github.run_id }}', 'run-id: 1'],
    ["always() && needs.release.result == 'success'", "needs.release.result == 'success'"],
    ["always() && needs.release.result == 'success'", 'always()'],
  ]) {
    assert.throws(() => assertReleaseGate(release.replace(...replacement), verification));
  }
  const makefile = await readFile(path.join(root, 'Makefile'), 'utf8');
  const target = makefile.match(/^check-update-integration: docker-image\n(\t[^\n]+)\n/m);
  assert.ok(target, 'integration checks must build their local fixture base image');
  for (const setting of [
    'PIPED_UPDATE_DOCKER_TESTS=1',
    'PIPED_UPDATE_COMPOSE_TESTS=1',
    'PIPED_UPDATE_COMPANION_TESTS=1',
  ]) {
    assert.ok(target[1].includes(setting));
  }
  for (const name of [
    'TestDockerUpdateRecreatesRealContainerAndRestoresFailedCandidate',
    'TestComposeUIUpdateAndRollbackSurviveRealReconciliation',
    'TestCompanionUpdatesEntireDeploymentFromTheRealUIEndpoint',
    'TestNativeUIUpdatesRefreshBothProcessesTwiceAndRollbackFailedSupervisor',
    'TestComposeStopDrainsActiveWorkBeforeSlowDatabaseClose',
  ]) {
    assert.ok(target[1].includes(name));
  }
  assert.ok(target[1].includes('$(GO_TEST) test -v -count=1 -timeout 30m'));
  assert.match(makefile, /go run \.\/scripts\/check-databases --memory 2g --database-packages/);
  assert.match(
    makefile,
    /check-databases: frontend\n\tgo run \.\/scripts\/check-databases --memory 2g --parallel \$\(DATABASE_TEST_PARALLELISM\)\n/,
  );
  assert.match(
    makefile,
    /^check-capacity: frontend docker-image$/m,
    'capacity checks must prepare their own Docker fixture base',
  );
});

test('verification reports remain untracked and ignored by Git', () => {
  const ignored = spawnSync(
    'git',
    ['check-ignore', '--no-index', 'test-results/checked-quality.txt'],
    {
      cwd: root,
      encoding: 'utf8',
    },
  );
  assert.equal(ignored.status, 0, ignored.stderr);
  assert.equal(ignored.stdout.trim(), 'test-results/checked-quality.txt');
  const tracked = spawnSync('git', ['ls-files', '--', 'test-results'], {
    cwd: root,
    encoding: 'utf8',
  });
  assert.equal(tracked.status, 0, tracked.stderr);
  assert.equal(tracked.stdout, '', 'verification reports must not be committed');
});

test('separate CI profiles execute the complete local check recipe without omitting or duplicating checks', () => {
  const commands = (targets) => {
    const result = spawnSync(
      'make',
      ['--no-print-directory', 'LOCAL_PARALLEL=0', '-n', '-o', 'frontend', ...targets],
      {
        cwd: root,
        env: process.env,
        encoding: 'utf8',
      },
    );
    assert.equal(result.status, 0, result.stderr);
    return result.stdout
      .split('\n')
      .filter((line) => line.trim())
      .sort();
  };
  assert.deepEqual(
    commands([
      'check-static',
      'test-production',
      'test-development',
      'test-race-production',
      'test-race-development',
      'test-frontend',
    ]),
    commands(['check']),
  );
});

test('the aggregate gate refuses failed, skipped, cancelled and missing matrix results', async () => {
  const source = job(await workflow('verify.yml'), 'checks');
  const guard = source.match(
    /run: (test "\$SUITES_RESULT" = success && test "\$PREPARE_RESULT" = success)/,
  );
  assert.ok(guard, 'aggregate gate must check the matrix result');
  for (const result of ['success', 'failure', 'cancelled', 'skipped', '', 'success\nfailure']) {
    for (const prepared of ['success', 'failure', 'cancelled', 'skipped', '']) {
      const checked = spawnSync('bash', ['-e', '-o', 'pipefail', '-c', guard[1]], {
        cwd: root,
        env: { ...process.env, SUITES_RESULT: result, PREPARE_RESULT: prepared },
        encoding: 'utf8',
        timeout: 5000,
      });
      assert.equal(checked.error, undefined);
      assert.equal(checked.status === 0, result === 'success' && prepared === 'success');
    }
  }
});

test('build and publication gates reject every unsuccessful dependency combination', async () => {
  const source = await workflow('release.yml');
  const condition = (name) => job(source, name).match(/^ {4}if: \$\{\{ (.+) \}\}$/m)[1];
  for (const result of ['success', 'failure', 'cancelled', 'skipped', '']) {
    assert.equal(
      runInNewContext(condition('images'), {
        needs: { release: { result } },
        always: () => true,
      }),
      result === 'success',
    );
  }
  for (const verification of ['success', 'failure', 'cancelled', 'skipped', '']) {
    for (const reuse of ['true', 'false', '']) {
      for (const fallback of ['success', 'failure', 'cancelled', 'skipped', '']) {
        for (const build of ['success', 'failure', 'cancelled', 'skipped', '']) {
          const needs = {
            verification: { result: verification, outputs: { reuse } },
            verify: { result: fallback },
            build: { result: build },
          };
          const verified =
            verification === 'success' && (reuse === 'true' || fallback === 'success');
          assert.equal(
            runInNewContext(condition('build'), { needs, always: () => true }),
            verified,
          );
          assert.equal(
            runInNewContext(condition('release'), { needs, always: () => true }),
            verified && build === 'success',
          );
        }
      }
    }
  }
});

test('publication rescans fail closed, retain failure output and do not continue after a failed architecture', async () => {
  const source = await workflow('release.yml');
  const block = source
    .match(/name: Rescan the existing binaries[\s\S]*? {8}run: \|\n((?: {10}[^\n]*\n)+)/)[1]
    .replace(/^ {10}/gm, '');
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-publication-rescan-'));
  try {
    await mkdir(path.join(directory, 'scripts'));
    await writeFile(path.join(directory, 'scripts/govulncheck.version'), 'v1.10.0\n');
    for (const status of [0, 1, 3]) {
      const script = `go() { printf '%s\\n' "$5"; return ${status}; }\n${block}`;
      const result = spawnSync('bash', ['-e', '-u', '-o', 'pipefail', '-c', script], {
        cwd: directory,
        encoding: 'utf8',
        timeout: 5000,
      });
      assert.equal(result.status === 0, status === 0);
      const expected =
        status === 0
          ? 'dist/prepared/piped-amd64\ndist/prepared/piped-arm64\n'
          : 'dist/prepared/piped-amd64\n';
      assert.equal(result.stdout, expected);
      assert.equal(
        await readFile(path.join(directory, 'test-results/release-scans/amd64.txt'), 'utf8'),
        'dist/prepared/piped-amd64\n',
      );
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('the publication identity guard rejects another verified commit, missing proof and mismatched tag identity', async () => {
  const release = await workflow('release.yml');
  const guard = release.match(
    /name: Require successful verification of this exact commit\n[\s\S]*? {8}run: \|\n((?: {10}[^\n]*\n)+)/,
  );
  assert.ok(guard);
  const script = guard[1].replace(/^ {10}/gm, '');
  const current = spawnSync('git', ['rev-parse', 'HEAD'], { cwd: root, encoding: 'utf8' });
  assert.equal(current.status, 0, current.stderr);
  const commit = current.stdout.trim();
  for (const [verified, requested, success] of [
    [commit, commit, true],
    ['', commit, false],
    ['0'.repeat(40), commit, false],
    [commit, '0'.repeat(40), false],
    [commit, 'invalid', false],
  ]) {
    const result = spawnSync('bash', ['-e', '-o', 'pipefail', '-c', script], {
      cwd: root,
      encoding: 'utf8',
      timeout: 5000,
      env: { ...process.env, VERIFIED_SHA: verified, GITHUB_SHA: requested },
    });
    assert.equal(result.error, undefined);
    assert.equal(result.signal, null);
    assert.equal(result.status === 0, success, 'publication identity guard accepted invalid proof');
  }
});

test('image tags publish only after signed release assets and preserve stable and beta channels', async () => {
  const release = await workflow('release.yml');
  const assertOrder = (source) => {
    const build = job(source, 'build');
    const publishing = job(source, 'release');
    const images = job(source, 'images');
    assert.match(build, /docker buildx bake --file release\.bake\.hcl/);
    assert.match(publishing, /^ {4}needs: \[verification, verify, build\]$/m);
    assert.match(images, /^ {4}needs: release$/m);
    assert.ok(
      publishing.indexOf('name: Attest the exact release manifest') <
        publishing.indexOf('name: Publish the GitHub release'),
    );
    assert.match(images, /name: Publish image tags after signed release assets exist/);
    assert.doesNotMatch(build, /imagetools create|--tag /);
  };
  assertOrder(release);
  assert.throws(() => assertOrder(release.replace('needs: release', 'needs: build')));
  assert.throws(() =>
    assertOrder(
      release.replace(
        'name: Publish image tags after signed release assets exist',
        'name: Missing tag gate',
      ),
    ),
  );
  const match = release.match(
    /name: Publish image tags after signed release assets exist\n[\s\S]*? {8}run: \|\n((?: {10}[^\n]*\n)+)/,
  );
  assert.ok(match);
  const script = match[1].replace(/^ {10}/gm, '');
  const digest = `ghcr.io/dj0rdj3/piped@sha256:${'a'.repeat(64)}`;
  const fixture = `node() { printf '%s' '${digest}'; }\ndocker() { printf '%s\\0' "$@"; }\n`;
  for (const [tag, expected] of [
    ['v1.0.0', ['--tag', 'ghcr.io/dj0rdj3/piped:v1.0.0', '--tag', 'ghcr.io/dj0rdj3/piped:latest']],
    [
      'v1.0.0-beta8',
      ['--tag', 'ghcr.io/dj0rdj3/piped:v1.0.0-beta8', '--tag', 'ghcr.io/dj0rdj3/piped:beta'],
    ],
    ['v1.0.0-rc.1', ['--tag', 'ghcr.io/dj0rdj3/piped:v1.0.0-rc.1']],
  ]) {
    const result = spawnSync(
      'bash',
      ['--noprofile', '--norc', '-e', '-u', '-o', 'pipefail', '-c', fixture + script],
      {
        cwd: root,
        encoding: 'utf8',
        env: {
          ...process.env,
          RELEASE_TAG: tag,
          IMAGE: 'ghcr.io/dj0rdj3/piped',
          RELEASE_IMAGE: digest,
        },
      },
    );
    assert.equal(result.error, undefined);
    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(result.stdout.split('\0').filter(Boolean), [
      'buildx',
      'imagetools',
      'create',
      ...expected,
      digest,
    ]);
  }
  for (const invalid of [
    '',
    'ghcr.io/attacker/piped@sha256:' + 'a'.repeat(64),
    'ghcr.io/dj0rdj3/piped:latest',
    `${digest}\n`,
    `${digest}a`,
  ]) {
    const result = spawnSync(
      'bash',
      ['--noprofile', '--norc', '-e', '-u', '-o', 'pipefail', '-c', fixture + script],
      {
        cwd: root,
        encoding: 'utf8',
        env: {
          ...process.env,
          RELEASE_TAG: 'v1.2.3',
          IMAGE: 'ghcr.io/dj0rdj3/piped',
          RELEASE_IMAGE: invalid,
        },
      },
    );
    assert.notEqual(result.status, 0);
    assert.equal(result.stdout, '', 'invalid image input must not reach Docker');
  }
});

test('the final coverage gate rejects missing, failed or unexpected collection results', async () => {
  const source = job(await workflow('verify.yml'), 'checks');
  const body = source
    .match(/case "\$COVERAGE_REQUIRED:\$COVERAGE_RESULT" in[\s\S]*?esac/)[0]
    .replace(/^ {10}/gm, '');
  for (const required of ['true', 'false', '', 'true\nfalse']) {
    for (const result of ['success', 'failure', 'cancelled', 'skipped', '']) {
      const checked = spawnSync('sh', ['-c', body], {
        encoding: 'utf8',
        env: { ...process.env, COVERAGE_REQUIRED: required, COVERAGE_RESULT: result },
      });
      assert.equal(
        checked.status === 0,
        (required === 'true' && result === 'success') ||
          (required === 'false' && result === 'skipped'),
      );
    }
  }
});

test(
  'Bake setup tolerates valid six-second startup but rejects unsafe graphs and enforces the existing process deadline',
  { timeout: 60000 },
  async () => {
    const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-bake-timeout-'));
    try {
      const source = await readFile(
        path.join(root, 'web/tests/scripts/release-artifacts.test.js'),
        'utf8',
      );
      const start = source.indexOf("describe('the real release Bake graph'");
      const end = source.indexOf("\ntest('binary and container exports", start);
      assert.ok(start >= 0 && end > start);
      const specification = source.slice(start, end);
      const graph = await readFile(path.join(root, 'release.bake.hcl'), 'utf8');
      const docker = spawnSync('sh', ['-c', 'command -v docker'], { encoding: 'utf8' });
      assert.equal(docker.status, 0, docker.stderr);
      const bin = path.join(directory, 'bin');
      await mkdir(bin);
      await writeFile(
        path.join(bin, 'docker'),
        `#!${process.execPath}
const { spawnSync } = require('node:child_process');
setTimeout(() => {
  const result = spawnSync(process.env.BAKE_REAL_DOCKER, process.argv.slice(2), { stdio: 'inherit' });
  process.exit(result.status === null ? 1 : result.status);
}, Number(process.env.BAKE_TOOL_DELAY_MS));
`,
        { mode: 0o700 },
      );
      await writeFile(
        path.join(directory, 'vitest.config.mjs'),
        "export default { test: { include: ['bake.test.mjs'], environment: 'node', maxWorkers: 1, testTimeout: 5000, hookTimeout: 5000 } };\n",
      );
      const prefix = `import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import process from 'node:process';
import { beforeAll, describe, test } from ${JSON.stringify(path.join(root, 'web/node_modules/vitest/dist/index.js'))};
const root = ${JSON.stringify(directory)};
const commit = '1234567890abcdef1234567890abcdef12345678';
`;
      const invoke = async (spec, hcl, delay) => {
        await writeFile(path.join(directory, 'bake.test.mjs'), prefix + spec);
        await writeFile(path.join(directory, 'release.bake.hcl'), hcl);
        return spawnSync(
          process.execPath,
          [
            path.join(root, 'web/node_modules/vitest/vitest.mjs'),
            'run',
            '--config',
            'vitest.config.mjs',
          ],
          {
            cwd: directory,
            encoding: 'utf8',
            timeout: 30000,
            maxBuffer: 2 * 1024 * 1024,
            env: {
              ...process.env,
              PATH: `${bin}${path.delimiter}${process.env.PATH}`,
              BAKE_REAL_DOCKER: docker.stdout.trim(),
              BAKE_TOOL_DELAY_MS: String(delay),
            },
          },
        );
      };
      let result = await invoke(specification, graph, 6000);
      assert.equal(result.error, undefined);
      assert.equal(result.status, 0, result.stdout + result.stderr);
      assert.match(result.stdout, /1 passed/);

      const shortSetup = specification.replace('}, 20000);', '}, 5000);');
      assert.notEqual(shortSetup, specification, 'the setup-bound mutation must apply');
      result = await invoke(shortSetup, graph, 6000);
      assert.equal(result.error, undefined);
      assert.notEqual(result.status, 0);
      assert.match(result.stdout + result.stderr, /Hook timed out in 5000ms/);

      const unsafe = graph.replaceAll('no-cache-filter = ["checked"]', 'no-cache-filter = []');
      assert.notEqual(unsafe, graph, 'the unchecked-stage mutation must apply');
      result = await invoke(specification, unsafe, 0);
      assert.equal(result.error, undefined);
      assert.notEqual(result.status, 0);
      assert.match(result.stdout + result.stderr, /AssertionError/);
      assert.match(result.stdout + result.stderr, /checked/);

      result = await invoke(specification, graph, 21000);
      assert.equal(result.error, undefined);
      assert.notEqual(result.status, 0);
      assert.match(result.stdout + result.stderr, /ETIMEDOUT/);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
);

function promotionStep(source, name) {
  const block = source.split(`      - name: ${name}\n`)[1]?.split(/^ {6}- /m)[0];
  assert.ok(block, `missing promotion step ${name}`);
  const script = block.match(/^ {8}run: \|\n((?: {10}[^\n]*\n)+)/m);
  assert.ok(script, `missing promotion script ${name}`);
  return script[1].replace(/^ {10}/gm, '');
}

test('image recovery validates tags and authenticates published provenance before registry access', async () => {
  const source = await workflow('promote-release-image.yml');
  assert.match(source, /workflow_dispatch:/);
  assert.doesNotMatch(source, /^ {2}(push|pull_request):/m);
  assert.match(source, /if: \$\{\{ github\.repository == 'dj0rdj3\/piped' \}\}/);
  assert.match(source, /ref: refs\/tags\/\$\{\{ inputs\.tag \}\}/);
  assert.match(source, /persist-credentials: false/);
  assert.match(source, /contents: read\n {6}packages: write/);
  assert.doesNotMatch(
    source,
    /contents: write|id-token: write|attestations: write|gh release create/,
  );
  assert.ok(
    source.indexOf('Validate the published release tag') <
      source.indexOf('Check out the published tag'),
  );
  assert.ok(
    source.indexOf('Authenticate the published image digest') < source.indexOf('Sign in to GHCR'),
  );
  const script = promotionStep(source, 'Validate the published release tag');
  for (const [tag, allowed] of [
    ['v1.1.0', true],
    ['v0.0.0', true],
    ['v1.2.3-beta.1', true],
    ['v1.2.3-' + 'a'.repeat(121), true],
    ['v1.2.3-' + 'a'.repeat(122), false],
    ['', false],
    ['main', false],
    ['refs/tags/v1.1.0', false],
    ['v01.1.0', false],
    ['v1.1.0\n', false],
    ['v1.1.0; echo unsafe', false],
  ]) {
    const result = spawnSync('bash', ['-e', '-u', '-o', 'pipefail', '-c', script], {
      env: { ...process.env, RELEASE_TAG: tag },
      encoding: 'utf8',
      timeout: 5000,
    });
    assert.equal(result.error, undefined);
    assert.equal(result.status === 0, allowed, tag);
  }
  const promote = promotionStep(source, 'Promote only the authenticated release image');
  for (const [tag, channel] of [
    ['v1.1.0', 'latest'],
    ['v1.2.0-beta1', 'beta'],
    ['v1.2.0-rc.1', null],
  ]) {
    const result = spawnSync(
      'bash',
      ['-e', '-u', '-o', 'pipefail', '-c', 'docker() { printf "%s\\0" "$@"; }\n' + promote],
      {
        env: {
          ...process.env,
          RELEASE_TAG: tag,
          RELEASE_IMAGE: 'ghcr.io/dj0rdj3/piped@sha256:' + 'a'.repeat(64),
        },
        encoding: 'utf8',
        timeout: 5000,
      },
    );
    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(result.stdout.split('\0').filter(Boolean), [
      'buildx',
      'imagetools',
      'create',
      '--tag',
      `ghcr.io/dj0rdj3/piped:${tag}`,
      ...(channel ? ['--tag', `ghcr.io/dj0rdj3/piped:${channel}`] : []),
      'ghcr.io/dj0rdj3/piped@sha256:' + 'a'.repeat(64),
    ]);
  }
});

for (const scenario of [
  'success',
  'draft',
  'missing-asset',
  'uploading-asset',
  'empty-asset',
  'asset-list',
  'release-tag',
  'format',
  'version',
  'commit',
  'source',
  'image-repository',
  'mutable-image',
  'image-newline',
  'json',
  'symlink',
  'oversize',
  'live-proof',
  'bundled-proof',
]) {
  test(`image recovery authentication rejects unsafe publication: ${scenario}`, async (t) => {
    const source = await workflow('promote-release-image.yml');
    const script = promotionStep(source, 'Authenticate the published image digest');
    const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-image-promotion-'));
    t.onTestFinished(() => rm(directory, { recursive: true, force: true }));
    const mocks = path.join(directory, 'mocks');
    await mkdir(mocks);
    const commit = '1234567890abcdef1234567890abcdef12345678';
    const image = 'ghcr.io/dj0rdj3/piped@sha256:' + 'a'.repeat(64);
    const manifest = { format: 1, version: 'v1.1.0', commit, image };
    if (scenario === 'format') {
      manifest.format = 2;
    }
    if (scenario === 'version') {
      manifest.version = 'v1.0.0';
    }
    if (scenario === 'commit') {
      manifest.commit = 'b'.repeat(40);
    }
    if (scenario === 'image-repository') {
      manifest.image = 'ghcr.io/attacker/piped@sha256:' + 'a'.repeat(64);
    }
    if (scenario === 'mutable-image') {
      manifest.image = 'ghcr.io/dj0rdj3/piped:latest';
    }
    if (scenario === 'image-newline') {
      manifest.image += '\nRELEASE_IMAGE=unsafe';
    }
    await writeFile(
      path.join(mocks, 'git'),
      '#!/bin/sh\n[ "$1 $2" = "rev-parse HEAD" ] || exit 99\nprintf "%s\\n" "$PIPED_PROMOTION_SOURCE"\n',
      { mode: 0o700 },
    );
    await writeFile(
      path.join(mocks, 'gh'),
      `#!/usr/bin/env node
import {appendFileSync, writeFileSync, symlinkSync, statSync} from 'node:fs';
const args = process.argv.slice(2);
appendFileSync(process.env.PIPED_PROMOTION_CALLS, JSON.stringify(args) + '\\n');
writeFileSync(process.env.PIPED_PROMOTION_WORK, JSON.stringify({directory: process.cwd(), mode: statSync('.').mode & 0o777}));
const scenario = process.env.PIPED_PROMOTION_SCENARIO;
if (args[0] === 'release' && args[1] === 'view') {
  const assets = ['piped-amd64', 'piped-arm64', 'piped-plugins.tar.gz', 'dependency-inventory.spdx.json', 'release-manifest.json', 'release-manifest.sigstore.json', 'SHA256SUMS'].map((name) => ({name, state: 'uploaded', size: 1}));
  if (scenario === 'missing-asset') assets.shift();
  if (scenario === 'uploading-asset') assets[0].state = 'uploading';
  if (scenario === 'empty-asset') assets[0].size = 0;
  console.log(JSON.stringify({tagName: scenario === 'release-tag' ? 'v1.0.0' : 'v1.1.0', isDraft: scenario === 'draft', assets: scenario === 'asset-list' ? null : assets}));
} else if (args[0] === 'release' && args[1] === 'download') {
  const filename = 'dist/published/release-manifest.json';
  writeFileSync(filename, scenario === 'json' ? '{' : process.env.PIPED_PROMOTION_MANIFEST);
  if (scenario === 'symlink') {
    symlinkSync('release-manifest.json', 'dist/published/release-manifest.sigstore.json');
  } else {
    writeFileSync('dist/published/release-manifest.sigstore.json', '{}');
  }
  if (scenario === 'oversize') writeFileSync(filename, ' '.repeat(1048577));
} else if (args[0] === 'attestation' && args[1] === 'verify') {
  if ((scenario === 'live-proof' && !args.includes('--bundle')) || (scenario === 'bundled-proof' && args.includes('--bundle'))) {
    console.error('fixture proof rejected'); process.exit(1);
  }
} else { console.error('unexpected fixture request'); process.exit(99); }
`,
      { mode: 0o700 },
    );
    const exported = path.join(directory, 'environment');
    const result = spawnSync('bash', ['-e', '-u', '-o', 'pipefail', '-c', script], {
      cwd: directory,
      encoding: 'utf8',
      timeout: 5000,
      env: {
        ...process.env,
        PATH: mocks + path.delimiter + process.env.PATH,
        RELEASE_TAG: 'v1.1.0',
        GITHUB_ENV: exported,
        RUNNER_TEMP: directory,
        PIPED_PROMOTION_CALLS: path.join(directory, 'calls.jsonl'),
        PIPED_PROMOTION_WORK: path.join(directory, 'work.json'),
        PIPED_PROMOTION_SOURCE: scenario === 'source' ? 'invalid' : commit,
        PIPED_PROMOTION_SCENARIO: scenario,
        PIPED_PROMOTION_MANIFEST: JSON.stringify(manifest),
      },
    });
    assert.equal(result.error, undefined);
    assert.equal(result.status === 0, scenario === 'success', result.stderr);
    const work = JSON.parse(await readFile(path.join(directory, 'work.json'), 'utf8'));
    assert.notEqual(work.directory, directory);
    assert.equal(work.mode, 0o700);
    await assert.rejects(lstat(work.directory), { code: 'ENOENT' });
    const calls = (await readFile(path.join(directory, 'calls.jsonl'), 'utf8'))
      .trim()
      .split('\n')
      .map(JSON.parse);
    assert.deepEqual(calls[0], [
      'release',
      'view',
      'v1.1.0',
      '--repo',
      'dj0rdj3/piped',
      '--json',
      'tagName,isDraft,assets',
    ]);
    assert.deepEqual(calls[1], [
      'release',
      'download',
      'v1.1.0',
      '--repo',
      'dj0rdj3/piped',
      '--dir',
      'dist/published',
      '--pattern',
      'release-manifest.json',
      '--pattern',
      'release-manifest.sigstore.json',
    ]);
    if (['success', 'live-proof', 'bundled-proof'].includes(scenario)) {
      const policy = [
        '--repo',
        'dj0rdj3/piped',
        '--cert-identity',
        'https://github.com/dj0rdj3/piped/.github/workflows/release.yml@refs/tags/v1.1.0',
        '--source-digest',
        commit,
        '--signer-digest',
        commit,
        '--source-ref',
        'refs/tags/v1.1.0',
        '--deny-self-hosted-runners',
      ];
      assert.deepEqual(calls[2], [
        'attestation',
        'verify',
        'dist/published/release-manifest.json',
        ...policy,
      ]);
      if (scenario !== 'live-proof') {
        assert.deepEqual(calls[3], [
          'attestation',
          'verify',
          'dist/published/release-manifest.json',
          '--bundle',
          'dist/published/release-manifest.sigstore.json',
          ...policy,
        ]);
      }
      assert.equal(calls.length, scenario === 'live-proof' ? 3 : 4);
    } else {
      assert.equal(calls.length, 2);
      assert.match(result.stderr, /AssertionError|SyntaxError/);
    }
    if (scenario === 'success') {
      assert.equal(await readFile(exported, 'utf8'), `RELEASE_IMAGE=${image}\n`);
    } else {
      await assert.rejects(readFile(exported), { code: 'ENOENT' });
    }
  });
}
