import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { mkdtemp, mkdir, readFile, rm, symlink, truncate, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';
import { releaseMetadata, sha256 } from '../../scripts/release-metadata.js';

const root = path.resolve('..');
const version = 'v1.0.0-beta8';
const commit = '0123456789abcdef0123456789abcdef01234567';
const created = '2026-12-09T12:00:00Z';
const digest = 'a'.repeat(64);
const integrity = `sha512-${createHash('sha512').update('fixture package').digest('base64')}`;
const moduleSum = `h1:${createHash('sha256').update('module contents').digest('base64')}`;

function inputFixture() {
  const build = (architecture) => ({
    GoVersion: 'go1.27.4',
    Path: 'piped/cmd/piped',
    Main: { Path: 'piped' },
    Settings: [
      { Key: 'CGO_ENABLED', Value: '0' },
      { Key: 'GOOS', Value: 'linux' },
      { Key: 'GOARCH', Value: architecture },
      { Key: '-trimpath', Value: 'true' },
    ],
    Deps: [{ Path: 'example.invalid/module', Version: 'v1.2.3', Sum: moduleSum }],
  });
  return {
    version,
    commit,
    created,
    image: `ghcr.io/dj0rdj3/piped@sha256:${digest}`,
    builds: { amd64: build('amd64'), arm64: build('arm64') },
    metadata: { amd64: { version, schema: digest }, arm64: { version, schema: digest } },
    runtimePackages: {
      amd64: 'tzdata-2026c-r1\nca-certificates-20261101-r0\nca-certificates-bundle-20261101-r0\n',
      arm64: 'ca-certificates-bundle-20261101-r0\nca-certificates-20261101-r0\ntzdata-2026c-r1\n',
    },
    lock: {
      lockfileVersion: 3,
      packages: {
        '': { name: 'fixture' },
        'node_modules/vue': {
          version: '3.5.46',
          resolved: 'https://registry.npmjs.org/vue/-/vue-3.5.46.tgz',
          integrity,
        },
        'node_modules/@scope/tool': {
          version: '1.2.3',
          resolved: 'https://registry.npmjs.org/@scope/tool/-/tool-1.2.3.tgz',
          integrity,
          dev: true,
        },
      },
    },
    hashes: {
      'piped-amd64': '1'.repeat(64),
      'piped-arm64': '2'.repeat(64),
      'piped-plugins.tar.gz': '3'.repeat(64),
    },
  };
}

test('release inventory records actual architecture graphs and canonical signed artifact identities', () => {
  const input = inputFixture();
  const { manifest, inventory } = releaseMetadata(input);
  const signed = JSON.parse(manifest);
  assert.deepEqual(signed, {
    format: 1,
    version,
    commit,
    schema: digest,
    image: input.image,
    assets: {
      'dependency-inventory.spdx.json': createHash('sha256').update(inventory).digest('hex'),
      ...input.hashes,
    },
  });
  assert.equal(
    manifest,
    `${JSON.stringify({ format: 1, version, commit, schema: digest, image: input.image, assets: Object.fromEntries(Object.entries(signed.assets).sort()) })}\n`,
  );
  const document = JSON.parse(inventory);
  assert.equal(document.spdxVersion, 'SPDX-2.3');
  assert.equal(document.dataLicense, 'CC0-1.0');
  assert.equal(document.creationInfo.created, created);
  assert.equal(
    document.documentNamespace,
    `https://github.com/dj0rdj3/piped/spdx/${version}/${commit}`,
  );
  assert.equal(document.packages.length, 8);
  for (const [name, expected] of [
    ['ca-certificates', '20261101-r0'],
    ['ca-certificates-bundle', '20261101-r0'],
    ['tzdata', '2026c-r1'],
  ]) {
    const dependency = document.packages.find((item) => item.name === name);
    assert.equal(dependency.versionInfo, expected);
    assert.equal(dependency.externalRefs[0].referenceLocator, `pkg:apk/alpine/${name}@${expected}`);
  }
  const ids = new Set([
    'SPDXRef-DOCUMENT',
    ...document.packages.map((item) => item.SPDXID),
    ...document.files.map((item) => item.SPDXID),
  ]);
  for (const relation of document.relationships) {
    assert.ok(ids.has(relation.spdxElementId) && ids.has(relation.relatedSpdxElement));
  }
  assert.equal(
    document.packages.find((item) => item.name === 'example.invalid/module').sourceInfo,
    `Go module content checksum: ${moduleSum}`,
  );
  const npm = document.packages.find((item) => item.name === '@scope/tool');
  assert.deepEqual(npm.checksums, [
    {
      algorithm: 'SHA512',
      checksumValue: createHash('sha512').update('fixture package').digest('hex'),
    },
  ]);
  assert.equal(npm.externalRefs[0].referenceLocator, 'pkg:npm/%40scope/tool@1.2.3');
  assert.ok(
    document.relationships.some(
      (item) =>
        item.spdxElementId === npm.SPDXID && item.relationshipType === 'BUILD_DEPENDENCY_OF',
    ),
  );
  assert.equal(document.files.length, 3);
  for (const file of document.files) {
    assert.equal(file.checksums[0].checksumValue, input.hashes[file.fileName.slice(2)]);
  }
  assert.equal(sha256('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  assert.deepEqual(releaseMetadata(input), { manifest, inventory });
});

test('the complete project lockfile retains authenticated bundled dependencies in the inventory', async () => {
  const input = inputFixture();
  input.lock = JSON.parse(await readFile(path.join(root, 'web/package-lock.json'), 'utf8'));
  const document = JSON.parse(releaseMetadata(input).inventory);
  const bundled = document.packages.filter((item) => item.sourceInfo?.startsWith('Bundled in '));
  assert.deepEqual(
    bundled.map((item) => `${item.name}@${item.versionInfo}`).sort(),
    [
      '@emnapi/core@1.11.3',
      '@emnapi/runtime@1.11.3',
      '@emnapi/wasi-threads@1.2.3',
      '@napi-rs/wasm-runtime@1.2.2',
      '@tybys/wasm-util@0.10.3',
      'tslib@2.8.1',
    ].sort(),
  );
  const parent = document.packages.find((item) => item.name === '@tailwindcss/oxide-wasm32-wasi');
  assert.equal(parent.checksums[0].algorithm, 'SHA512');
  for (const dependency of bundled) {
    assert.equal(dependency.downloadLocation, 'NOASSERTION');
    assert.equal(dependency.checksums, undefined);
    assert.equal(
      dependency.sourceInfo,
      "Bundled in node_modules/@tailwindcss/oxide-wasm32-wasi; contents are authenticated by that package archive's SHA512 checksum.",
    );
    assert.ok(
      document.relationships.some(
        (relation) =>
          relation.spdxElementId === parent.SPDXID &&
          relation.relatedSpdxElement === dependency.SPDXID &&
          relation.relationshipType === 'CONTAINS',
      ),
    );
  }
});

test('nested bundled packages bind to an authenticated enclosing archive and reject missing or unsafe parents', () => {
  const input = inputFixture();
  const parent = 'node_modules/@scope/tool';
  const child = `${parent}/node_modules/bundled`;
  const grandchild = `${child}/node_modules/nested`;
  input.lock.packages[parent].inBundle = false;
  input.lock.packages[child] = { version: '2.3.4', inBundle: true, dev: true };
  input.lock.packages[grandchild] = { version: '5.6.7', inBundle: true, dev: true };
  const document = JSON.parse(releaseMetadata(input).inventory);
  assert.equal(
    document.packages.find((item) => item.name === 'nested').sourceInfo,
    "Bundled in node_modules/@scope/tool; contents are authenticated by that package archive's SHA512 checksum.",
  );
  for (const mutate of [
    (value) => {
      delete value.lock.packages[parent];
    },
    (value) => {
      value.lock.packages[parent].link = true;
    },
    (value) => {
      delete value.lock.packages[parent].integrity;
    },
    (value) => {
      value.lock.packages[parent].resolved = 'http://registry.example/package';
    },
    (value) => {
      value.lock.packages[parent].inBundle = true;
    },
    (value) => {
      value.lock.packages[child].inBundle = 'true';
    },
  ]) {
    const broken = JSON.parse(JSON.stringify(input));
    mutate(broken);
    assert.throws(() => releaseMetadata(broken));
  }
});

test('release metadata refuses ambiguous sources, unsupported builds and incomplete inventories', () => {
  const mutations = [
    (input) => {
      input.runtimePackages.amd64 = '';
    },
    (input) => {
      input.runtimePackages.amd64 = 'x'.repeat(4097);
    },
    (input) => {
      input.runtimePackages.amd64 = 'tzdata-2026c-r1\n';
    },
    (input) => {
      input.runtimePackages.arm64 += 'tzdata-2026c-r1\n';
    },
    (input) => {
      input.runtimePackages.arm64 = input.runtimePackages.arm64.replace('2026c-r1', '2026c-r2');
    },
    (input) => {
      input.runtimePackages.amd64 += 'shell-1.0\n';
    },
    (input) => {
      input.runtimePackages.amd64 = undefined;
    },
    (input) => {
      input.version = 'v1.0.0\n';
    },
    (input) => {
      input.version = 'v01.0.0';
    },
    (input) => {
      input.commit += '\n';
    },
    (input) => {
      input.created = '2026-02-30T00:00:00Z';
    },
    (input) => {
      input.image = 'ghcr.io/attacker/piped:beta';
    },
    (input) => {
      input.builds.amd64.Path = 'unrelated/command';
    },
    (input) => {
      input.builds.amd64.Main.Path = 'unrelated';
    },
    (input) => {
      input.builds.amd64.Main.Replace = { Path: '/private/source' };
    },
    (input) => {
      input.builds.amd64.GoVersion = 'development';
    },
    (input) => {
      input.builds.amd64.Settings[0].Value = '1';
    },
    (input) => {
      input.builds.amd64.Settings[1].Value = 'windows';
    },
    (input) => {
      input.builds.amd64.Settings[2].Value = 'arm64';
    },
    (input) => {
      input.builds.amd64.Settings[3].Value = 'false';
    },
    (input) => {
      input.builds.amd64.Deps[0].Replace = { Path: '/private/module' };
    },
    (input) => {
      input.builds.amd64.Deps[0].Sum = 'not authenticated';
    },
    (input) => {
      input.builds.amd64.Deps.push(input.builds.amd64.Deps[0]);
    },
    (input) => {
      input.builds.arm64.Deps[0].Version = 'v9.0.0';
    },
    (input) => {
      input.builds.arm64.GoVersion = 'go1.27.3';
    },
    (input) => {
      input.metadata.amd64.version = 'v1.0.0';
    },
    (input) => {
      input.metadata.arm64.schema = 'b'.repeat(64);
    },
    (input) => {
      input.metadata.amd64.schema = 'A'.repeat(64);
    },
    (input) => {
      input.lock.lockfileVersion = 2;
    },
    (input) => {
      input.lock.packages['private/path'] = input.lock.packages['node_modules/vue'];
    },
    (input) => {
      input.lock.packages['node_modules/vue'].link = true;
    },
    (input) => {
      input.lock.packages['node_modules/vue'].resolved = 'http://registry.npmjs.org/package';
    },
    (input) => {
      input.lock.packages['node_modules/vue'].resolved =
        'https://secret@registry.npmjs.org/package';
    },
    (input) => {
      input.lock.packages['node_modules/vue'].integrity = 'sha512-wrong';
    },
    (input) => {
      input.lock.packages['node_modules/vue'].version = '';
    },
    (input) => {
      input.lock.packages['node_modules/vue'].version = '1.0.0\n';
    },
    (input) => {
      input.lock.packages['node_modules/'] = input.lock.packages['node_modules/vue'];
    },
    (input) => {
      delete input.hashes['piped-amd64'];
    },
    (input) => {
      input.hashes.unexpected = digest;
    },
  ];
  for (const mutate of mutations) {
    const input = inputFixture();
    mutate(input);
    assert.throws(() => releaseMetadata(input));
  }
});

test('release metadata CLI hashes real files, bounds inputs and refuses to overwrite published artifacts', async () => {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-release-metadata-'));
  try {
    const input = inputFixture();
    input.lock = JSON.parse(await readFile(path.join(root, 'web/package-lock.json'), 'utf8'));
    const lockfile = path.join(directory, 'package-lock.json');
    await writeFile(lockfile, JSON.stringify(input.lock));
    for (const architecture of ['amd64', 'arm64']) {
      const target = path.join(directory, 'binaries', `linux_${architecture}`);
      await mkdir(target, { recursive: true });
      await writeFile(
        path.join(target, 'piped-build.json'),
        JSON.stringify(input.builds[architecture]),
      );
      await writeFile(
        path.join(target, 'piped-version.json'),
        JSON.stringify(input.metadata[architecture]),
      );
      await writeFile(
        path.join(target, 'runtime-packages.txt'),
        input.runtimePackages[architecture],
      );
    }
    for (const name of Object.keys(input.hashes)) {
      await writeFile(path.join(directory, name), `${name} fixture`);
    }
    await writeFile(
      path.join(directory, 'image-metadata.json'),
      JSON.stringify({ 'containerimage.digest': `sha256:${digest}` }),
    );
    const invoke = (args = [directory, version, commit, created, lockfile]) =>
      spawnSync(
        process.execPath,
        [path.join(root, 'web/scripts/release-metadata-cli.mjs'), ...args],
        { encoding: 'utf8', timeout: 20000 },
      );
    assert.equal(invoke([]).status, 1);
    const runtimePath = path.join(directory, 'binaries/linux_amd64/runtime-packages.txt');
    await truncate(runtimePath, 4097);
    assert.equal(invoke().status, 1);
    await writeFile(runtimePath, input.runtimePackages.amd64);
    const result = invoke();
    assert.equal(result.status, 0, result.stderr);
    const manifestPath = path.join(directory, 'release-manifest.json');
    const manifest = JSON.parse(await readFile(manifestPath, 'utf8'));
    const inventory = JSON.parse(
      await readFile(path.join(directory, 'dependency-inventory.spdx.json'), 'utf8'),
    );
    assert.equal(
      inventory.packages.filter((item) => item.sourceInfo?.startsWith('Bundled in ')).length,
      6,
    );
    assert.equal(
      manifest.assets['piped-amd64'],
      createHash('sha256').update('piped-amd64 fixture').digest('hex'),
    );
    assert.equal(
      manifest.assets['dependency-inventory.spdx.json'],
      createHash('sha256')
        .update(await readFile(path.join(directory, 'dependency-inventory.spdx.json')))
        .digest('hex'),
    );
    assert.equal(invoke().status, 1);
    assert.deepEqual(JSON.parse(await readFile(manifestPath, 'utf8')), manifest);
    await truncate(lockfile, 8 * 1024 * 1024 + 1);
    assert.equal(invoke().status, 1);
    await writeFile(lockfile, JSON.stringify(input.lock));
    const asset = path.join(directory, 'piped-amd64');
    await truncate(asset, 256 * 1024 * 1024 + 1);
    assert.equal(invoke().status, 1);
    await truncate(asset, 0);
    assert.equal(invoke().status, 1);
    await rm(asset);
    await symlink(lockfile, asset);
    assert.equal(invoke().status, 1);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
