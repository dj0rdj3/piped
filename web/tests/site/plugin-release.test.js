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
  assert.match(workflow, /--target plugins\s+\\\n\s+--output type=local,dest=dist/);
  assert.match(
    workflow,
    /dist\/piped-amd64 dist\/piped-arm64 dist\/piped-plugins.tar.gz dist\/SHA256SUMS/,
  );
  assert.doesNotMatch(workflow, /\.piped-plugin/);
  const fixture = await mkdtemp(path.join(root, '.tooling-check-release-'));
  onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  for (const name of ['amd64', 'arm64']) {
    await mkdir(path.join(fixture, 'dist/binaries/linux_' + name), { recursive: true });
    await writeFile(path.join(fixture, 'dist/binaries/linux_' + name + '/piped'), name);
  }
  await writeFile(path.join(fixture, 'dist/piped-plugins.tar.gz'), 'one plugin bundle');
  const step = workflow.split('- name: Package release assets\n')[1].split('\n      - name:')[0];
  const script = step
    .split('run: |\n')[1]
    .split('\n')
    .map((line) => line.slice(10))
    .join('\n');
  await run('/bin/sh', ['-ec', script], { cwd: fixture });
  const checksums = await readFile(path.join(fixture, 'dist/SHA256SUMS'), 'utf8');
  assert.equal(checksums.trim().split('\n').length, 3);
  for (const [name, value] of [
    ['piped-amd64', 'amd64'],
    ['piped-arm64', 'arm64'],
    ['piped-plugins.tar.gz', 'one plugin bundle'],
  ]) {
    assert.ok(checksums.includes(createHash('sha256').update(value).digest('hex') + '  ' + name));
  }
  await run('sha256sum', ['-c', 'SHA256SUMS'], { cwd: path.join(fixture, 'dist') });
});
