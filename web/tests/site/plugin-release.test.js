import assert from 'node:assert/strict';
import process from 'node:process';
import { readFile, writeFile, mkdir, mkdtemp, rm } from 'node:fs/promises';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { createHash } from 'node:crypto';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test, onTestFinished } from 'vitest';

const run = promisify(execFile);
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

test('the release builds all portable plugin packages into one checked bundle and excludes them from runtime', async () => {
  const dockerfile = await readFile(path.join(root, '../Dockerfile'), 'utf8');
  const sources = dockerfile
    .split('AS backend-source\n')[1]
    .split('FROM backend-source AS build')[0];
  assert.doesNotMatch(sources, /--from=frontend|npm|\/out\/piped/);
  const stage = dockerfile
    .split('FROM backend-source AS plugin-packages\n')[1]
    .split('\nFROM scratch AS plugins')[0];
  const script = stage.slice(stage.indexOf('    set -eu;')).replaceAll('\\\n', ' ');
  assert.match(
    dockerfile,
    /FROM scratch AS plugins\nCOPY --from=plugin-packages \/out\/piped-plugins.tar.gz \/piped-plugins.tar.gz/,
  );
  assert.doesNotMatch(
    dockerfile.split('FROM scratch AS runtime')[1],
    /plugin-packages|piped-plugins|piped-plugin/,
  );
  const ignore = await readFile(path.join(root, '../.dockerignore'), 'utf8');
  assert.match(ignore, /^!scripts\/pack-plugin\/\*\*$/m);
  for (const failure of ['', 'alpha']) {
    const fixture = await mkdtemp(path.join(root, '.tooling-check-plugins-'));
    onTestFinished(() => rm(fixture, { recursive: true, force: true }));
    await mkdir(path.join(fixture, 'tools'));
    await writeFile(
      path.join(fixture, 'tools/go'),
      await readFile(path.join(root, 'tests/site/fixtures/plugin-go.sh')),
      { mode: 0o700 },
    );
    for (const name of ['alpha', 'beta']) {
      await mkdir(path.join(fixture, 'bundled-plugins', name, 'package/ui'), { recursive: true });
      await writeFile(
        path.join(fixture, 'bundled-plugins', name, 'package/manifest.json'),
        JSON.stringify({ id: name }),
      );
      await writeFile(
        path.join(fixture, 'bundled-plugins', name, 'package/ui/index.html'),
        'view-' + name,
      );
    }
    await mkdir(path.join(fixture, 'bundled-plugins/not-a-package'));
    const calls = path.join(fixture, 'calls');
    const command = script
      .replaceAll('/out/', fixture + '/out/')
      .replaceAll('/tmp/plugin-build', fixture + '/plugin-build');
    const execute = () =>
      run('/bin/sh', ['-c', command], {
        cwd: fixture,
        env: {
          ...process.env,
          PATH: path.join(fixture, 'tools') + ':' + process.env.PATH,
          CGO_ENABLED: '0',
          PIPED_BUNDLE_CALLS: calls,
          PIPED_BUNDLE_FAIL: failure,
        },
      });
    if (failure) {
      await assert.rejects(execute, (error) => error.code === 17);
      await assert.rejects(readFile(path.join(fixture, 'out/piped-plugins.tar.gz')), {
        code: 'ENOENT',
      });
      assert.equal(await readFile(calls, 'utf8'), 'build\n');
      continue;
    }
    await execute();
    assert.equal(await readFile(calls, 'utf8'), 'build\nrun\nbuild\nrun\n');
    const archive = path.join(fixture, 'out/piped-plugins.tar.gz');
    const listing = await run('tar', ['-tzf', archive]);
    assert.deepEqual(listing.stdout.trim().split('\n').sort(), [
      'piped-plugins/',
      'piped-plugins/APPROVALS',
      'piped-plugins/SHA256SUMS',
      'piped-plugins/alpha.piped-plugin',
      'piped-plugins/beta.piped-plugin',
    ]);
    const extracted = path.join(fixture, 'extracted');
    await mkdir(extracted);
    await run('tar', ['-xzf', archive, '-C', extracted]);
    await run('sha256sum', ['-c', 'SHA256SUMS'], { cwd: path.join(extracted, 'piped-plugins') });
    const approvals = [];
    for (const name of ['alpha', 'beta']) {
      const payload = `portable WASI package ${name}\n`;
      assert.equal(
        await readFile(path.join(extracted, 'piped-plugins', name + '.piped-plugin'), 'utf8'),
        payload,
      );
      approvals.push(name + '@' + createHash('sha256').update(payload).digest('hex'));
    }
    assert.deepEqual(
      (await readFile(path.join(extracted, 'piped-plugins/APPROVALS'), 'utf8')).trim().split('\n'),
      approvals,
    );
  }
});

test('GitHub releases publish one official-plugin bundle with outer checksums', async () => {
  const workflow = await readFile(path.join(root, '../.github/workflows/release.yml'), 'utf8');
  const bake = await readFile(path.join(root, '../release.bake.hcl'), 'utf8');
  assert.match(workflow, /docker buildx bake --file release\.bake\.hcl[^\n]+ release/);
  const group = bake.match(/group "release"\s*\{\s*targets\s*=\s*(\[[^\]]+\])/)[1];
  assert.ok(JSON.parse(group).includes('plugins'), 'the shared build must export plugins');
  const plugins = bake.match(/target "plugins"\s*\{([\s\S]*?)\n\}/)[1];
  assert.match(plugins, /target\s*=\s*"plugins"/);
  assert.match(plugins, /output\s*=\s*\["type=local,dest=dist"\]/);
  assert.match(
    workflow,
    /dist\/prepared\/piped-amd64 dist\/prepared\/piped-arm64 dist\/prepared\/piped-plugins.tar.gz dist\/prepared\/SHA256SUMS/,
  );
  assert.doesNotMatch(workflow, /\.piped-plugin/);
  const fixture = await mkdtemp(path.join(root, '.tooling-check-release-'));
  onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  const prepared = path.join(fixture, 'dist/prepared');
  await mkdir(prepared, { recursive: true });
  const expected = {
    'piped-amd64': 'amd64',
    'piped-arm64': 'arm64',
    'piped-plugins.tar.gz': 'one plugin bundle',
    'dependency-inventory.spdx.json': 'dependency inventory',
    'release-manifest.json': 'canonical manifest',
    'release-manifest.sigstore.json': 'signed provenance',
  };
  for (const [name, value] of Object.entries(expected)) {
    if (name !== 'release-manifest.sigstore.json') {
      await writeFile(path.join(prepared, name), value);
    }
  }
  const bundle = path.join(fixture, 'signed-bundle.json');
  await writeFile(bundle, expected['release-manifest.sigstore.json']);
  const scripts = [...workflow.matchAll(/^ {8}run: \|\n((?: {10}[^\n]*\n)+)/gm)].map((match) =>
    match[1].replace(/^ {10}/gm, ''),
  );
  const script = scripts.find((value) => value.includes('> SHA256SUMS'));
  assert.ok(script, 'publication must generate outer release checksums');
  await run('/bin/sh', ['-ec', script], {
    cwd: fixture,
    env: { ...process.env, BUNDLE_PATH: bundle },
  });
  const checksums = await readFile(path.join(prepared, 'SHA256SUMS'), 'utf8');
  const actual = checksums.trim().split('\n');
  assert.equal(actual.length, 6);
  assert.deepEqual(
    actual.sort(),
    Object.entries(expected)
      .map(([name, value]) => createHash('sha256').update(value).digest('hex') + '  ' + name)
      .sort(),
  );
  await run('sha256sum', ['-c', 'SHA256SUMS'], { cwd: prepared });
  assert.equal(
    await readFile(path.join(prepared, 'release-manifest.sigstore.json'), 'utf8'),
    'signed provenance',
  );
  await writeFile(path.join(prepared, 'piped-plugins.tar.gz'), 'changed bundle');
  await assert.rejects(run('sha256sum', ['-c', 'SHA256SUMS'], { cwd: prepared }));
});
