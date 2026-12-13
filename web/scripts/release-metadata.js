import assert from 'node:assert/strict';
import { Buffer } from 'node:buffer';
import { createHash } from 'node:crypto';

const repository = 'https://github.com/dj0rdj3/piped';
const versionPattern =
  /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*)?$/;
const digestPattern = /^[a-f0-9]{64}$(?![\s\S])/;

export function sha256(value) {
  return createHash('sha256').update(value).digest('hex');
}

function packageRecord(id, name, version, location = 'NOASSERTION') {
  assert.equal(typeof name, 'string');
  assert.ok(
    name.length > 0 &&
      name.length <= 512 &&
      [...name].every((character) => character >= ' ' && character !== '\u007f'),
  );
  assert.equal(typeof version, 'string');
  assert.ok(
    version.length > 0 &&
      version.length <= 256 &&
      [...version].every((character) => character >= ' ' && character !== '\u007f'),
  );
  return {
    SPDXID: id,
    name,
    versionInfo: version,
    downloadLocation: location,
    filesAnalyzed: false,
    licenseConcluded: 'NOASSERTION',
    licenseDeclared: 'NOASSERTION',
    copyrightText: 'NOASSERTION',
  };
}

function inspectBuild(info, architecture) {
  assert.equal(info.Path, 'piped/cmd/piped');
  assert.equal(info.Main.Path, 'piped');
  assert.equal(info.Main.Replace, undefined);
  assert.match(info.GoVersion, /^go[0-9]+\.[0-9]+\.[0-9]+$/);
  const settings = new Map(info.Settings.map(({ Key, Value }) => [Key, Value]));
  assert.equal(settings.get('CGO_ENABLED'), '0');
  assert.equal(settings.get('GOOS'), 'linux');
  assert.equal(settings.get('GOARCH'), architecture);
  assert.equal(settings.get('-trimpath'), 'true');
  const dependencies = new Map();
  for (const module of info.Deps) {
    assert.equal(module.Replace, undefined, 'release dependencies cannot use local replacements');
    assert.match(module.Sum, /^h1:[A-Za-z0-9+/]{43}=$/);
    assert.ok(!dependencies.has(module.Path), 'duplicate module in binary');
    dependencies.set(module.Path, { version: module.Version, sum: module.Sum });
  }
  return [...dependencies].sort(([left], [right]) => left.localeCompare(right, 'en'));
}

function npmArchive(packages, location) {
  let archive = location;
  while (packages[archive].inBundle !== undefined && packages[archive].inBundle !== false) {
    assert.equal(packages[archive].inBundle, true, 'invalid bundled dependency marker');
    const separator = archive.lastIndexOf('/node_modules/');
    assert.ok(separator > 0, 'bundled dependency has no enclosing archive');
    archive = archive.slice(0, separator);
    assert.ok(packages[archive] && !packages[archive].link, 'missing bundled dependency archive');
  }
  const dependency = packages[archive];
  const resolved = new URL(dependency.resolved);
  assert.ok(resolved.protocol === 'https:' && !resolved.username && !resolved.password);
  assert.match(dependency.integrity, /^sha512-[A-Za-z0-9+/]{86}==$/);
  return { location: archive, resolved, integrity: dependency.integrity };
}

export function releaseMetadata({
  version,
  commit,
  created,
  image,
  builds,
  metadata,
  runtimePackages,
  lock,
  hashes,
}) {
  assert.ok(
    version.length <= 128 && version.trim() === version && versionPattern.test(version),
    'invalid release tag',
  );
  assert.match(commit, /^[a-f0-9]{40}$(?![\s\S])/, 'invalid source commit');
  assert.match(created, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/);
  assert.equal(new Date(created).toISOString(), created.replace('Z', '.000Z'));
  assert.match(image, /^ghcr\.io\/dj0rdj3\/piped@sha256:[a-f0-9]{64}$(?![\s\S])/);
  const amd64 = inspectBuild(builds.amd64, 'amd64');
  const arm64 = inspectBuild(builds.arm64, 'arm64');
  assert.deepEqual(amd64, arm64, 'architecture dependency graphs differ');
  assert.equal(builds.amd64.GoVersion, builds.arm64.GoVersion);
  for (const architecture of ['amd64', 'arm64']) {
    assert.equal(metadata[architecture].version, version);
    assert.match(metadata[architecture].schema, digestPattern);
  }
  assert.equal(metadata.amd64.schema, metadata.arm64.schema);
  assert.equal(lock.lockfileVersion, 3);
  const packages = [packageRecord('SPDXRef-Piped', 'Piped', version, repository)];
  const relationships = [
    {
      spdxElementId: 'SPDXRef-DOCUMENT',
      relationshipType: 'DESCRIBES',
      relatedSpdxElement: 'SPDXRef-Piped',
    },
  ];
  const addDependency = (id, name, dependencyVersion, location, buildOnly) => {
    packages.push(packageRecord(id, name, dependencyVersion, location));
    relationships.push({
      spdxElementId: id,
      relationshipType: buildOnly ? 'BUILD_DEPENDENCY_OF' : 'DEPENDENCY_OF',
      relatedSpdxElement: 'SPDXRef-Piped',
    });
  };
  const runtime = (text) => {
    assert.equal(typeof text, 'string');
    assert.ok(text.length > 0 && text.length <= 4096);
    const entries = text
      .trim()
      .split('\n')
      .map((line) => {
        const match = /^(ca-certificates(?:-bundle)?|tzdata)-([0-9][0-9A-Za-z._+~-]{0,127})$/.exec(
          line,
        );
        assert.ok(match, 'unexpected runtime package metadata');
        return [match[1], match[2]];
      })
      .sort(([left], [right]) => left.localeCompare(right, 'en'));
    assert.deepEqual(
      entries.map(([name]) => name),
      ['ca-certificates', 'ca-certificates-bundle', 'tzdata'],
    );
    return entries;
  };
  const runtimeDependencies = runtime(runtimePackages.amd64);
  assert.deepEqual(
    runtimeDependencies,
    runtime(runtimePackages.arm64),
    'runtime data packages differ between architectures',
  );
  for (const [name, packageVersion] of runtimeDependencies) {
    addDependency(
      `SPDXRef-Apk-${name}`,
      name,
      packageVersion,
      'https://pkgs.alpinelinux.org/',
      false,
    );
    packages.at(-1).sourceInfo =
      'Alpine package recorded by the image build; only its CA roots or timezone data are copied into the scratch runtime.';
    packages.at(-1).externalRefs = [
      {
        referenceCategory: 'PACKAGE-MANAGER',
        referenceType: 'purl',
        referenceLocator: `pkg:apk/alpine/${name}@${packageVersion}`,
      },
    ];
  }
  addDependency(
    'SPDXRef-Go',
    'Go toolchain and standard library',
    builds.amd64.GoVersion,
    'https://go.dev/dl/',
    true,
  );
  for (const [name, module] of amd64) {
    const id = `SPDXRef-Go-${sha256(name)}`;
    addDependency(id, name, module.version, 'NOASSERTION', false);
    packages.at(-1).sourceInfo = `Go module content checksum: ${module.sum}`;
    packages.at(-1).externalRefs = [
      {
        referenceCategory: 'PACKAGE-MANAGER',
        referenceType: 'purl',
        referenceLocator: `pkg:golang/${name}@${module.version}`,
      },
    ];
  }
  for (const [location, dependency] of Object.entries(lock.packages).sort(([left], [right]) =>
    left.localeCompare(right, 'en'),
  )) {
    if (location === '') {
      continue;
    }
    assert.ok(
      location.startsWith('node_modules/') && !dependency.link,
      'unsupported npm dependency',
    );
    const name = location.slice(location.lastIndexOf('node_modules/') + 'node_modules/'.length);
    const archive = npmArchive(lock.packages, location);
    const id = `SPDXRef-Npm-${sha256(location)}`;
    const bundled = archive.location !== location;
    addDependency(
      id,
      name,
      dependency.version,
      bundled ? 'NOASSERTION' : archive.resolved.href,
      dependency.dev === true,
    );
    if (bundled) {
      packages.at(-1).sourceInfo =
        `Bundled in ${archive.location}; contents are authenticated by that package archive's SHA512 checksum.`;
      relationships.push({
        spdxElementId: `SPDXRef-Npm-${sha256(archive.location)}`,
        relationshipType: 'CONTAINS',
        relatedSpdxElement: id,
      });
    } else {
      packages.at(-1).checksums = [
        {
          algorithm: 'SHA512',
          checksumValue: Buffer.from(archive.integrity.slice(7), 'base64').toString('hex'),
        },
      ];
    }
    packages.at(-1).externalRefs = [
      {
        referenceCategory: 'PACKAGE-MANAGER',
        referenceType: 'purl',
        referenceLocator: `pkg:npm/${name.replace('@', '%40')}@${dependency.version}`,
      },
    ];
  }
  const files = [];
  for (const name of ['piped-amd64', 'piped-arm64', 'piped-plugins.tar.gz']) {
    assert.match(hashes[name], digestPattern);
    const id = `SPDXRef-File-${sha256(name)}`;
    files.push({
      SPDXID: id,
      fileName: `./${name}`,
      fileTypes: ['BINARY'],
      checksums: [{ algorithm: 'SHA256', checksumValue: hashes[name] }],
      licenseConcluded: 'NOASSERTION',
      copyrightText: 'NOASSERTION',
    });
    relationships.push({
      spdxElementId: 'SPDXRef-Piped',
      relationshipType: 'CONTAINS',
      relatedSpdxElement: id,
    });
  }
  const inventory = `${JSON.stringify({ spdxVersion: 'SPDX-2.3', dataLicense: 'CC0-1.0', SPDXID: 'SPDXRef-DOCUMENT', name: `Piped ${version}`, documentNamespace: `${repository}/spdx/${version}/${commit}`, creationInfo: { created, creators: ['Tool: Piped release metadata'] }, documentComment: 'Go modules from both release binaries, Go standard library/toolchain, npm locked runtime/build dependencies, container CA/timezone data package versions, and release artifact hashes. Go h1 values describe module contents, not archive hashes. Runtime data package records identify their source packages, not an assertion that every package file is included.', packages, files, relationships }, null, 2)}\n`;
  const assets = { ...hashes, 'dependency-inventory.spdx.json': sha256(inventory) };
  assert.equal(Object.keys(assets).length, 4);
  const manifest = `${JSON.stringify({ format: 1, version, commit, schema: metadata.amd64.schema, image, assets: Object.fromEntries(Object.entries(assets).sort(([left], [right]) => left.localeCompare(right, 'en'))) })}\n`;
  return { manifest, inventory };
}
