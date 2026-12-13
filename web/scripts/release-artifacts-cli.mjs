import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { copyFile, lstat, mkdir, readFile, readdir, writeFile, appendFile } from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { spawnSync } from 'node:child_process';
import {
  currentDatabase,
  preparedFiles,
  releaseContext,
  scanMetadata,
  validateBuildProvenance,
  validatePreparedManifest,
  validateReceipt,
} from './release-artifacts.js';

function command(name, args) {
  const result = spawnSync(name, args, {
    encoding: 'utf8',
    timeout: 60000,
    maxBuffer: 2 * 1024 * 1024,
  });
  assert.equal(result.status, 0, `${name} failed release artifact verification: ${result.stderr}`);
  return result.stdout;
}

async function regularFile(file, limit) {
  const info = await lstat(file);
  assert.ok(
    info.isFile() && info.size > 0 && info.size <= limit,
    'expected a bounded regular release file',
  );
}

async function readBounded(file, limit = 65536) {
  await regularFile(file, limit);
  return readFile(file, 'utf8');
}

async function digest(file) {
  await regularFile(file, 256 * 1024 * 1024);
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(file)) {
    hash.update(chunk);
  }
  return hash.digest('hex');
}

const [mode, directory] = process.argv.slice(2);
assert.equal(process.argv.length, 4, 'use prepare, verify or freshness with a release directory');
assert.ok(['prepare', 'verify', 'freshness'].includes(mode));
const commit = command('git', ['rev-parse', 'HEAD']).trim();
assert.equal(
  command('git', ['rev-parse', '--verify', `${process.env.GITHUB_SHA}^{commit}`]).trim(),
  commit,
);
const context = releaseContext(process.env, commit);
const root = fileURLToPath(new URL('../../', import.meta.url));
const scanner = (await readBounded(path.join(root, 'scripts/govulncheck.version'))).trim();
const prepared = mode === 'prepare' ? path.join(directory, 'prepared') : directory;

if (mode === 'prepare') {
  const bake = JSON.parse(
    await readBounded(path.join(directory, 'bake-metadata.json'), 2 * 1024 * 1024),
  );
  await writeFile(path.join(directory, 'image-metadata.json'), JSON.stringify(bake.image), {
    flag: 'wx',
  });
  for (const arch of ['amd64', 'arm64']) {
    await copyFile(
      path.join(directory, 'binaries', `linux_${arch}`, 'piped'),
      path.join(directory, `piped-${arch}`),
    );
  }
  const created = command('git', ['show', '-s', '--format=%cI', 'HEAD']).trim();
  command(process.execPath, [
    fileURLToPath(new URL('./release-metadata-cli.mjs', import.meta.url)),
    directory,
    context.version,
    commit,
    new Date(created).toISOString().replace('.000Z', 'Z'),
    path.join(root, 'web/package-lock.json'),
  ]);
  await mkdir(prepared);
  const files = {};
  for (const name of preparedFiles) {
    const scan = /^piped-(amd64|arm64)\.scan\.txt$/.exec(name);
    const source = scan
      ? path.join(directory, 'binaries', `linux_${scan[1]}`, 'piped-scan.txt')
      : path.join(directory, name);
    if (scan) {
      scanMetadata(await readBounded(source, 1024 * 1024), scanner);
    }
    await copyFile(source, path.join(prepared, name));
    files[name] = await digest(path.join(prepared, name));
  }
  const receipt = { format: 1, ...context, files };
  validateReceipt(receipt, context);
  await writeFile(path.join(prepared, 'build-receipt.json'), `${JSON.stringify(receipt)}\n`, {
    flag: 'wx',
  });
} else {
  const receipt = JSON.parse(await readBounded(path.join(prepared, 'build-receipt.json')));
  validateReceipt(receipt, context);
  if (mode === 'verify') {
    assert.deepEqual(
      (await readdir(prepared)).sort(),
      [...preparedFiles, 'build-receipt.json', 'build-receipt.sigstore.json'].sort(),
    );
    await regularFile(path.join(prepared, 'build-receipt.sigstore.json'), 1024 * 1024);
    const provenance = JSON.parse(
      command('gh', [
        'attestation',
        'verify',
        path.join(prepared, 'build-receipt.json'),
        '--bundle',
        path.join(prepared, 'build-receipt.sigstore.json'),
        '--repo',
        'dj0rdj3/piped',
        '--cert-identity',
        `https://github.com/dj0rdj3/piped/.github/workflows/release.yml@refs/tags/${context.version}`,
        '--cert-oidc-issuer',
        'https://token.actions.githubusercontent.com',
        '--source-digest',
        commit,
        '--source-ref',
        `refs/tags/${context.version}`,
        '--signer-digest',
        commit,
        '--deny-self-hosted-runners',
        '--format',
        'json',
      ]),
    );
    validateBuildProvenance(provenance, context);
  }
  for (const name of preparedFiles) {
    assert.equal(
      await digest(path.join(prepared, name)),
      receipt.files[name],
      `prepared artifact changed: ${name}`,
    );
  }
  const manifest = JSON.parse(await readBounded(path.join(prepared, 'release-manifest.json')));
  validatePreparedManifest(manifest, context, receipt.files);
  const revision = await currentDatabase();
  const revisions = [];
  for (const arch of ['amd64', 'arm64']) {
    const report =
      mode === 'freshness' && process.env.RESCANNED === 'true'
        ? path.join('test-results/release-scans', `${arch}.txt`)
        : path.join(prepared, `piped-${arch}.scan.txt`);
    revisions.push(scanMetadata(await readBounded(report, 1024 * 1024), scanner));
  }
  const fresh = revisions.every((value) => value === revision);
  if (mode === 'verify') {
    assert.ok(process.env.GITHUB_OUTPUT, 'missing release artifact outputs');
    await appendFile(process.env.GITHUB_OUTPUT, `rescan=${!fresh}\nimage=${manifest.image}\n`);
  } else {
    assert.ok(
      fresh,
      'vulnerability database changed; retry publication to rescan the existing binaries',
    );
  }
}
