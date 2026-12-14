import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  chmod,
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  rm,
  symlink,
  writeFile,
} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';
import {
  acquireWorkspace,
  cloneSource,
  copyTree,
  createSource,
  git,
  hash,
  linkRuntime,
  publicSource,
  replaceBinary,
  replaceTree,
} from '../../scripts/local-workspace.js';

async function fixture() {
  const root = await mkdtemp(path.join(os.tmpdir(), 'piped-local-fixture-'));
  const put = async (name, data, mode) => {
    const file = path.join(root, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, data, mode ? { mode } : {});
  };
  await put('Makefile', 'all:\n\ttrue\n');
  await put('.gitignore', '.env\n.cache/\n.tools/\nnode_modules/\ndist/\ntest-results/\n');
  await put('web/node_modules/dependency/index.js', 'export const value = 1;\n');
  return {
    root,
    put,
    cleanup: async () => {
      await rm(root, { recursive: true, force: true });
      const namespace = path.join(
        os.tmpdir(),
        `piped-local-${process.getuid()}-${hash(root).slice(0, 16)}`,
      );
      await rm(namespace, { recursive: true, force: true });
    },
  };
}

test('public snapshots include current uncommitted inputs and executable modes while deployment state and original Git configuration stay private', async () => {
  const f = await fixture();
  try {
    await f.put('internal/current.go', 'package current\n');
    await f.put('scripts/executable.sh', '#!/bin/sh\nexit 0\n', 0o755);
    await f.put('.env.example', 'KEY=\n');
    git(f.root, ['init', '--initial-branch=main', '--template=']);
    for (const name of [
      '.env',
      '.git/private-note',
      'data/piped.db',
      'web/.env.local',
      'web/dist/index.html',
      'web/dist-site/index.html',
      'web/.tooling-check-probe/file',
      'tests/fixture.db',
      '.cache/secret',
    ]) {
      await f.put(name, 'private or generated\n');
    }
    await symlink(path.join(f.root, '.env'), path.join(f.root, 'web/.env.link'));
    const source = await publicSource(f.root);
    assert.deepEqual(
      source.files.map((file) => file.path),
      ['.env.example', '.gitignore', 'Makefile', 'internal/current.go', 'scripts/executable.sh'],
    );
    assert.equal(source.files.find((file) => file.path.endsWith('.sh')).mode, 0o755);
    assert.equal(source.files.find((file) => file.path.endsWith('.go')).mode, 0o644);
    assert.ok(!source.files.some((file) => file.data.toString().includes('private')));
    const previous = source.digest;
    await f.put('internal/current.go', 'package changed\n');
    assert.notEqual((await publicSource(f.root)).digest, previous);
    await symlink(path.join(f.root, '.env'), path.join(f.root, 'internal/leak.go'));
    await assert.rejects(publicSource(f.root), /regular file/);
  } finally {
    await f.cleanup();
  }
});

test('the snapshot allowlist covers every currently tracked project input, including new local tooling', async () => {
  const root = path.resolve('..');
  const files = new Set((await publicSource(root)).files.map((file) => file.path));
  const tracked = git(root, ['ls-files']).split('\n');
  assert.ok(tracked.length > 900);
  assert.deepEqual(
    tracked.filter((name) => !files.has(name)),
    [],
  );
  assert.ok(files.has('web/scripts/local-verification.js'));
});

test('isolated workspaces have independent mutable files and frontend caches, sharing installed dependencies and normal build caches only', async () => {
  const f = await fixture();
  try {
    await f.put('internal/current.go', 'package current\n');
    await f.put('web/fixtures/archive.out', 'public archived fixture');
    await f.put('web/input.js', 'public file');
    await f.put('web/input/leaf.js', 'public nested file');
    await f.put(
      '.gitignore',
      (await readFile(path.join(f.root, '.gitignore'), 'utf8')) + '*.out\n',
    );
    await f.put('web/node_modules/.vite/stale', 'original cache');
    await f.put('web/node_modules/.vite-temp/stale', 'original cache');
    await f.put('web/node_modules/.cache/stale', 'original cache');
    const source = await publicSource(f.root);
    const first = path.join(f.root, 'first');
    const second = path.join(f.root, 'second');
    const commit = await createSource(f.root, first, source);
    await cloneSource(f.root, first, second);
    assert.equal(git(second, ['rev-parse', 'HEAD']), commit);
    assert.equal(
      await readFile(path.join(second, 'web/fixtures/archive.out'), 'utf8'),
      'public archived fixture',
    );
    const exported = spawnSync(
      'make',
      [
        '--no-print-directory',
        '--file',
        path.join(path.resolve('..'), 'Makefile'),
        'LOCAL_PARALLEL=0',
        '--eval',
        "print-cache: ; @node -e 'console.log(JSON.stringify([process.env.GOCACHE,process.env.GOPATH,process.env.npm_config_cache]))'",
        'print-cache',
      ],
      { cwd: second, encoding: 'utf8' },
    );
    assert.equal(exported.status, 0, exported.stderr);
    assert.deepEqual(
      JSON.parse(exported.stdout),
      ['go-build', 'go', 'npm'].map((name) => path.join(f.root, '.cache', name)),
    );

    assert.equal((await publicSource(second)).digest, source.digest);
    await writeFile(path.join(second, 'internal/current.go'), 'changed clone');
    assert.equal(
      await readFile(path.join(first, 'internal/current.go'), 'utf8'),
      'package current\n',
    );
    assert.equal(
      await readFile(path.join(f.root, 'internal/current.go'), 'utf8'),
      'package current\n',
    );
    assert.ok((await lstat(path.join(second, '.cache/go-build'))).isSymbolicLink());
    assert.ok((await lstat(path.join(second, 'web/node_modules/dependency'))).isSymbolicLink());
    assert.ok(!(await lstat(path.join(second, 'web/node_modules'))).isSymbolicLink());
    assert.deepEqual(await readdir(path.join(second, 'web/node_modules')), ['dependency']);
    await mkdir(path.join(second, 'web/node_modules/.vite'));
    await writeFile(path.join(second, 'web/node_modules/.vite/new'), 'clone cache');
    assert.equal(
      await readFile(path.join(f.root, 'web/node_modules/.vite/stale'), 'utf8'),
      'original cache',
    );
    await assert.rejects(linkRuntime(f.root, second), /EEXIST/);
    assert.throws(() => git(first, ['not-a-real-command']));
  } finally {
    await f.cleanup();
  }
});

test('workspace locks preserve live and interrupted work until workers have stopped, even when the original coordinator is dead', async () => {
  const f = await fixture();
  let active;
  try {
    active = await acquireWorkspace(f.root);
    await assert.rejects(acquireWorkspace(f.root), /already exists/);
    const dead = spawnSync(process.execPath, ['-e', ''], { encoding: 'utf8' });
    assert.equal(dead.status, 0, dead.stderr);
    await writeFile(
      path.join(active, 'owner.json'),
      JSON.stringify({ root: f.root, pid: dead.pid }),
    );
    await writeFile(path.join(active, 'unfinished-output'), 'preserve');
    await assert.rejects(acquireWorkspace(f.root), /remaining workers/);
    assert.equal(await readFile(path.join(active, 'unfinished-output'), 'utf8'), 'preserve');
    await chmod(path.dirname(active), 0o755);
    await assert.rejects(acquireWorkspace(f.root), /private/);
    await chmod(path.dirname(active), 0o700);
  } finally {
    if (active) {
      await rm(path.dirname(active), { recursive: true });
    }
    await f.cleanup();
  }
});

test('directory promotion preserves previous reports on invalid input and refuses symlink escapes', async () => {
  const f = await fixture();
  try {
    await f.put('old/result', 'previous');
    await f.put('new/nested/result', 'new');
    const old = path.join(f.root, 'old');
    const next = path.join(f.root, 'new');
    await replaceTree(next, old);
    assert.equal(await readFile(path.join(old, 'nested/result'), 'utf8'), 'new');
    await assert.rejects(lstat(path.join(old, 'result')), /ENOENT/);
    await symlink('/missing', path.join(next, 'unsafe'));
    await assert.rejects(replaceTree(next, old), /regular file/);
    assert.equal(await readFile(path.join(old, 'nested/result'), 'utf8'), 'new');
    assert.deepEqual(
      (await readdir(f.root)).filter((name) => name.includes('.local-')),
      [],
    );
    await symlink(old, path.join(f.root, 'linked'));
    await assert.rejects(
      copyTree(path.join(f.root, 'linked'), path.join(f.root, 'output')),
      /symlink/,
    );
    await assert.rejects(copyTree(old, path.join(f.root, 'linked')), /symlink/);
    await assert.rejects(replaceTree(old, path.join(f.root, 'linked')), /symlink/);
    await assert.rejects(
      copyTree(path.join(old, 'nested/result'), path.join(f.root, 'output')),
      /symlink/,
    );
    const absent = path.join(f.root, 'fresh');
    await replaceTree(old, absent);
    assert.equal(await readFile(path.join(absent, 'nested/result'), 'utf8'), 'new');
  } finally {
    await f.cleanup();
  }
});

test('binary promotion preserves executable permissions, validates final bytes and never writes through a destination symlink', async () => {
  const f = await fixture();
  try {
    await f.put('compiled', '#!/bin/sh\nexit 0\n', 0o755);
    await f.put('original', 'leave unchanged');
    const source = path.join(f.root, 'compiled');
    const destination = path.join(f.root, 'binary');
    const digest = hash(await readFile(source));
    await symlink(path.join(f.root, 'original'), destination);
    await assert.rejects(replaceBinary(source, destination, '0'.repeat(64)), /changed after/);
    assert.ok((await lstat(destination)).isSymbolicLink());
    await replaceBinary(source, destination, digest);
    assert.ok((await lstat(destination)).isFile());
    assert.ok((await lstat(destination)).mode & 0o111);
    assert.equal(hash(await readFile(destination)), digest);
    assert.equal(await readFile(path.join(f.root, 'original'), 'utf8'), 'leave unchanged');
    await chmod(source, 0o644);
    await assert.rejects(replaceBinary(source, destination, digest), /executable/);
    await assert.rejects(
      replaceBinary(path.join(f.root, 'web/node_modules/dependency'), destination, digest),
      /executable/,
    );
    assert.deepEqual(
      (await readdir(f.root)).filter((name) => name.includes('.local-')),
      [],
    );
  } finally {
    await f.cleanup();
  }
});

test('fresh coverage recreates auxiliary measurements on repeated runs, rejecting the cached-result mutation', async () => {
  const f = await fixture();
  const project = path.resolve('..');
  try {
    await f.put('go.mod', 'module piped\n\ngo 1.27.5\n');
    await f.put(
      'scripts/test-go/main.go',
      await readFile(path.join(project, 'scripts/test-go/main.go')),
    );
    await f.put(
      'internal/config/config.go',
      'package config\nfunc IsRuntimeSetting(string) bool { return false }\n',
    );
    await f.put(
      'internal/cachefixture/value.go',
      'package cachefixture\nfunc Value() int { return 7 }\n',
    );
    await f.put(
      'tests/_go/internal/cachefixture/value_test.go',
      `package cachefixture
import("os";"os/exec";"testing")
func TestFresh(t *testing.T) {
 if Value()!=7 { t.Fatal("wrong result") }
 for _, key:=range []string{"PIPED_RECOVERY_DEPENDENCY_COVERAGE_PROFILE","PIPED_STORE_CATALOG_COVERAGE_PROFILE","PIPED_WASI_COVERAGE_PROFILE"} {
  if output,err:=exec.Command("sh","-c",\`printf 'fresh measurement' > "$1"\`,"sh",os.Getenv(key)).CombinedOutput();err!=nil { t.Fatal(err,string(output)) }
 }
}
`,
    );
    const original = await readFile(path.join(project, 'Makefile'), 'utf8');
    const run = () =>
      spawnSync(
        'make',
        [
          '--no-print-directory',
          '-o',
          'frontend',
          'LOCAL_PARALLEL=0',
          'GO_PACKAGES=./internal/cachefixture',
          'GO_COVER_PACKAGES=./internal/cachefixture',
          `GOCACHE=${path.join(project, '.cache/go-build')}`,
          'coverage-production',
          'coverage-development',
        ],
        {
          cwd: f.root,
          encoding: 'utf8',
          timeout: 25000,
          env: {
            ...process.env,
            PATH: path.join(project, '.tools/go/bin') + path.delimiter + process.env.PATH,
          },
        },
      );
    const outputs = ['production', 'development'].flatMap((profile) =>
      ['recovery-dependencies', 'store-catalog', 'sdk-wasi'].map((name) =>
        path.join(f.root, 'test-results/coverage', `${name}-${profile}.out`),
      ),
    );
    const expectFresh = async () => {
      for (const file of outputs) {
        assert.equal(await readFile(file, 'utf8'), 'fresh measurement');
      }
    };
    const clear = async () => {
      for (const file of outputs) {
        await rm(file, { force: true });
      }
    };
    await f.put(
      'Makefile',
      original
        .replaceAll(' test -count=1 -coverpkg=', ' test -coverpkg=')
        .replaceAll(
          ' test -count=1 -tags development -coverpkg=',
          ' test -tags development -coverpkg=',
        ),
    );
    const warm = run();
    assert.equal(warm.status, 0, warm.stdout + warm.stderr);
    await expectFresh();
    await clear();
    const cached = run();
    assert.equal(cached.status, 0, cached.stdout + cached.stderr);
    assert.match(cached.stdout, /\(cached\)/);
    await assert.rejects(
      expectFresh(),
      /ENOENT/,
      'cached success must not stand in for a fresh auxiliary profile',
    );
    await f.put('Makefile', original);
    for (let repeat = 0; repeat < 2; repeat++) {
      await clear();
      const measured = run();
      assert.equal(measured.status, 0, measured.stdout + measured.stderr);
      await expectFresh();
      assert.doesNotMatch(measured.stdout, /\(cached\)/);
    }
  } finally {
    await f.cleanup();
  }
}, 60000);

test('Git-backed snapshots exclude ignored local files while retaining tracked fixtures and new uncommitted source', async () => {
  const f = await fixture();
  try {
    git(f.root, ['init', '--initial-branch=main', '--template=']);
    await f.put(
      '.gitignore',
      (await readFile(path.join(f.root, '.gitignore'), 'utf8')) +
        '*.out\nweb/private.json\nweb/scratch/\n',
    );
    await f.put('web/src/new.js', 'export const value = 7;\n');
    await f.put('web/fixture.out', 'public fixture');
    git(f.root, ['add', '--force', 'web/fixture.out']);
    await f.put('web/private.json', 'private local configuration');
    await chmod(path.join(f.root, 'web/private.json'), 0o000);
    await f.put('web/scratch/data.out', 'local build debris');
    const source = await publicSource(f.root);
    assert.ok(source.files.some((file) => file.path === 'web/src/new.js'));
    assert.ok(source.files.some((file) => file.path === 'web/fixture.out'));
    assert.ok(
      !source.files.some(
        (file) => file.path === 'web/private.json' || file.path.startsWith('web/scratch/'),
      ),
    );
    const output = path.join(f.root, 'copy');
    await createSource(f.root, output, source);
    assert.equal(await readFile(path.join(output, 'web/fixture.out'), 'utf8'), 'public fixture');
    await assert.rejects(lstat(path.join(output, 'web/private.json')), /ENOENT/);
    await assert.rejects(lstat(path.join(output, 'web/scratch')), /ENOENT/);
    assert.equal((await publicSource(output)).digest, source.digest);
  } finally {
    await f.cleanup();
  }
});
