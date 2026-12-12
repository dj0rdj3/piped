import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { lstat, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { releaseMetadata } from './release-metadata.js';

const [directory, version, commit, created, lockfile] = process.argv.slice(2);
assert.equal(
  process.argv.length,
  7,
  'usage: release-metadata-cli.mjs DIRECTORY VERSION COMMIT UTC_DATE LOCKFILE',
);
async function readJSON(file) {
  return JSON.parse(await readMetadata(file));
}
async function readMetadata(file, limit = 8 * 1024 * 1024) {
  const info = await lstat(file);
  assert.ok(
    info.isFile() && info.size > 0 && info.size <= limit,
    'metadata must be a bounded regular file',
  );
  return readFile(file, 'utf8');
}
const builds = {};
const metadata = {};
const hashes = {};
const runtimePackages = {};
for (const architecture of ['amd64', 'arm64']) {
  builds[architecture] = await readJSON(
    path.join(directory, 'binaries', `linux_${architecture}`, 'piped-build.json'),
  );
  metadata[architecture] = await readJSON(
    path.join(directory, 'binaries', `linux_${architecture}`, 'piped-version.json'),
  );
  runtimePackages[architecture] = await readMetadata(
    path.join(directory, 'binaries', `linux_${architecture}`, 'runtime-packages.txt'),
    4096,
  );
}
for (const name of ['piped-amd64', 'piped-arm64', 'piped-plugins.tar.gz']) {
  const file = path.join(directory, name);
  const info = await lstat(file);
  assert.ok(
    info.isFile() && info.size > 0 && info.size <= 256 * 1024 * 1024,
    'asset must be a bounded regular file',
  );
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(file)) {
    hash.update(chunk);
  }
  hashes[name] = hash.digest('hex');
}
const lock = await readJSON(lockfile);
const image = `ghcr.io/dj0rdj3/piped@${(await readJSON(path.join(directory, 'image-metadata.json')))['containerimage.digest']}`;
const result = releaseMetadata({
  version,
  commit,
  created,
  image,
  builds,
  metadata,
  runtimePackages,
  lock,
  hashes,
});
await writeFile(path.join(directory, 'dependency-inventory.spdx.json'), result.inventory, {
  flag: 'wx',
  mode: 0o644,
});
await writeFile(path.join(directory, 'release-manifest.json'), result.manifest, {
  flag: 'wx',
  mode: 0o644,
});
