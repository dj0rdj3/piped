import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdtemp, mkdir, readFile, writeFile, rm, symlink, truncate } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { beforeAll, describe, test } from 'vitest';
import {
  currentDatabase,
  databaseRevision,
  preparedFiles,
  releaseContext,
  scanMetadata,
  validateBuildProvenance,
  validatePreparedManifest,
  validateReceipt,
} from '../../scripts/release-artifacts.js';

const root = path.resolve('..');
const commit = '1234567890abcdef1234567890abcdef12345678';
const context = { version: 'v1.2.3', commit, run: '12345', attempt: '1' };
const modified = '2026-12-12T12:30:00Z';
const scanner = 'v1.10.0';
const report = (revision = modified) =>
  `Scanner: govulncheck@v1.10.0\nDB: https://vuln.go.dev\nDB updated: ${revision.slice(0, -1).replace('T', ' ')} +0000 UTC\n\nNo vulnerabilities found.\n`;
const clone = (value) => JSON.parse(JSON.stringify(value));
const hash = (value) => createHash('sha256').update(value).digest('hex');

function environment() {
  return {
    GITHUB_REPOSITORY: 'dj0rdj3/piped',
    GITHUB_EVENT_NAME: 'push',
    GITHUB_REF: 'refs/tags/v1.2.3',
    RELEASE_TAG: 'v1.2.3',
    GITHUB_RUN_ID: '12345',
    GITHUB_RUN_ATTEMPT: '1',
  };
}

function provenance() {
  const workflow =
    'https://github.com/dj0rdj3/piped/.github/workflows/release.yml@refs/tags/v1.2.3';
  return [
    {
      verificationResult: {
        statement: { predicateType: 'https://slsa.dev/provenance/v1' },
        signature: {
          certificate: {
            subjectAlternativeName: workflow,
            issuer: 'https://token.actions.githubusercontent.com',
            buildSignerURI: workflow,
            buildSignerDigest: commit,
            runnerEnvironment: 'github-hosted',
            sourceRepositoryURI: 'https://github.com/dj0rdj3/piped',
            sourceRepositoryDigest: commit,
            sourceRepositoryRef: 'refs/tags/v1.2.3',
            sourceRepositoryIdentifier: '1470841029',
            sourceRepositoryOwnerURI: 'https://github.com/dj0rdj3',
            sourceRepositoryOwnerIdentifier: '51521841',
            buildConfigURI: workflow,
            buildConfigDigest: commit,
            buildTrigger: 'push',
            runInvocationURI: 'https://github.com/dj0rdj3/piped/actions/runs/12345/attempts/1',
            sourceRepositoryVisibilityAtSigning: 'public',
          },
        },
      },
    },
  ];
}

test('release reuse binds the tag, source, official push and original build attempt across publication retries', () => {
  assert.deepEqual(releaseContext(environment(), commit), context);
  assert.deepEqual(
    releaseContext({ ...environment(), GITHUB_RUN_ATTEMPT: '2', BUILD_ATTEMPT: '1' }, commit),
    context,
  );
  for (const changes of [
    { GITHUB_REPOSITORY: 'attacker/piped' },
    { GITHUB_EVENT_NAME: 'pull_request' },
    { GITHUB_REF: 'refs/heads/main' },
    { RELEASE_TAG: 'v01.2.3' },
    { RELEASE_TAG: 'v1.2.3\n' },
    { RELEASE_TAG: `v1.2.3-${'a'.repeat(128)}`, GITHUB_REF: `refs/tags/v1.2.3-${'a'.repeat(128)}` },
    { GITHUB_RUN_ID: '0' },
    { GITHUB_RUN_ID: '12345\n' },
    { GITHUB_RUN_ATTEMPT: '0' },
    { BUILD_ATTEMPT: '2' },
    { BUILD_ATTEMPT: '1\n' },
  ]) {
    assert.throws(() => releaseContext({ ...environment(), ...changes }, commit));
  }
  assert.throws(() => releaseContext(environment(), '0'.repeat(39)));
  assert.equal(
    releaseContext(
      { ...environment(), RELEASE_TAG: 'v2.0.0-rc.1', GITHUB_REF: 'refs/tags/v2.0.0-rc.1' },
      commit,
    ).version,
    'v2.0.0-rc.1',
  );
});

test('scan reuse requires unambiguous actual scanner metadata and exact database revision, preserving submillisecond changes', () => {
  assert.equal(scanMetadata(report(), scanner), modified);
  assert.equal(databaseRevision('2026-12-12T12:30:00.000Z'), modified);
  assert.equal(
    databaseRevision('2026-12-12T12:30:00.123456789Z'),
    '2026-12-12T12:30:00.123456789Z',
  );
  for (const value of [
    '',
    '2026-02-31T12:30:00Z',
    '2026-12-12T25:00:00Z',
    `${modified}\n`,
    '2026-12-12T12:30:00+00:00',
  ]) {
    assert.throws(() => databaseRevision(value));
  }
  for (const text of [
    '',
    report().replace('govulncheck@v1.10.0', 'govulncheck@v1.9.0'),
    report().replace('https://vuln.go.dev', 'http://attacker.invalid'),
    report().replace('DB updated:', 'Updated:'),
    `${report()}Scanner: govulncheck@v1.10.0\n`,
  ]) {
    assert.throws(() => scanMetadata(text, scanner));
  }
});

test('signed receipts cover every expected file and reject different sources, runs, attempts, extra paths or hashes', () => {
  assert.deepEqual([...preparedFiles].sort(), [
    'dependency-inventory.spdx.json',
    'piped-amd64',
    'piped-amd64.scan.txt',
    'piped-arm64',
    'piped-arm64.scan.txt',
    'piped-plugins.tar.gz',
    'release-manifest.json',
  ]);
  const receipt = {
    format: 1,
    ...context,
    files: Object.fromEntries(preparedFiles.map((name) => [name, hash(name)])),
  };
  validateReceipt(receipt, context);
  for (const name of ['version', 'commit', 'run', 'attempt', 'format']) {
    assert.throws(() => validateReceipt({ ...receipt, [name]: 'different' }, context));
  }
  assert.throws(() => validateReceipt({ ...receipt, extra: true }, context));
  for (const name of preparedFiles) {
    const missing = clone(receipt);
    delete missing.files[name];
    assert.throws(() => validateReceipt(missing, context));
    assert.throws(() =>
      validateReceipt({ ...receipt, files: { ...receipt.files, [name]: 'x'.repeat(64) } }, context),
    );
  }
  assert.throws(() =>
    validateReceipt({ ...receipt, files: { ...receipt.files, '../outside': hash('x') } }, context),
  );
});

test('the CLI prepares real hashed files, authenticates the handoff and only rescans when database data changes', async () => {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-release-handoff-'));
  const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' };
  for (const name of [
    'GIT_DIR',
    'GIT_WORK_TREE',
    'GIT_INDEX_FILE',
    'GIT_OBJECT_DIRECTORY',
    'GIT_ALTERNATE_OBJECT_DIRECTORIES',
  ]) {
    delete env[name];
  }
  const git = (...args) => {
    const result = spawnSync('git', args, { cwd: directory, env, encoding: 'utf8' });
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  };
  try {
    git('init', '--initial-branch=main', '--template=');
    await writeFile(path.join(directory, 'input.txt'), 'source fixture');
    git('add', 'input.txt');
    git(
      '-c',
      'user.name=Artifact fixture',
      '-c',
      'user.email=fixture@example.invalid',
      '-c',
      'commit.gpgsign=false',
      '-c',
      'core.hooksPath=/dev/null',
      'commit',
      '-qm',
      'fixture',
    );
    const actualCommit = git('rev-parse', 'HEAD');
    const dist = path.join(directory, 'dist');
    const output = path.join(directory, 'output');
    const api = path.join(directory, 'api.json');
    const calls = path.join(directory, 'calls.jsonl');
    const database = path.join(directory, 'database.json');
    const bin = path.join(directory, 'bin');
    const preload = path.join(directory, 'database.mjs');
    await mkdir(bin);
    await mkdir(dist);
    await writeFile(database, JSON.stringify({ modified }));
    await writeFile(
      preload,
      "import fs from 'node:fs';\nimport assert from 'node:assert/strict';\nimport { registerHooks } from 'node:module';\nregisterHooks({ load(url, context, next) { const result = next(url, context); if (url.endsWith('/release-artifacts-cli.mjs')) { if(process.env.MUTATE_FRESHNESS) result.source = String(result.source).replace('const fresh = revisions.every', 'const fresh = true || revisions.every'); if(process.env.MUTATE_HASHES) result.source = String(result.source).replaceAll('await digest(path.join(prepared, name))', 'receipt.files[name]'); } return result; } });\nglobalThis.fetch = async (url, options) => { assert.equal(url, 'https://vuln.go.dev/index/db.json'); assert.equal(options.redirect, 'error'); if(process.env.FAIL_DATABASE) throw new Error('database unavailable'); return new Response(fs.readFileSync(process.env.TEST_DATABASE)); };\n",
    );
    await writeFile(
      path.join(bin, 'gh'),
      `#!${process.execPath}\nconst fs = require('node:fs');\nfs.appendFileSync(process.env.TEST_CALLS,JSON.stringify(process.argv.slice(2))+'\\n');\nif(process.env.FAIL_SIGNATURE) process.exit(1);\nprocess.stdout.write(fs.readFileSync(process.env.TEST_PROVENANCE));\n`,
      { mode: 0o700 },
    );
    const proof = JSON.stringify(provenance()).replaceAll(commit, actualCommit);
    await writeFile(api, proof);
    const imageDigest = 'a'.repeat(64);
    await writeFile(
      path.join(dist, 'bake-metadata.json'),
      JSON.stringify({ image: { 'containerimage.digest': `sha256:${imageDigest}` } }),
    );
    for (const arch of ['amd64', 'arm64']) {
      const target = path.join(dist, 'binaries', `linux_${arch}`);
      await mkdir(target, { recursive: true });
      const build = {
        GoVersion: 'go1.27.5',
        Path: 'piped/cmd/piped',
        Main: { Path: 'piped' },
        Deps: [],
        Settings: [
          { Key: 'CGO_ENABLED', Value: '0' },
          { Key: 'GOOS', Value: 'linux' },
          { Key: 'GOARCH', Value: arch },
          { Key: '-trimpath', Value: 'true' },
        ],
      };
      await writeFile(path.join(target, 'piped'), `verified ${arch} fixture`);
      await writeFile(path.join(target, 'piped-build.json'), JSON.stringify(build));
      await writeFile(
        path.join(target, 'piped-version.json'),
        JSON.stringify({ version: 'v1.2.3', schema: 'b'.repeat(64) }),
      );
      await writeFile(
        path.join(target, 'runtime-packages.txt'),
        'ca-certificates-20261101-r0\nca-certificates-bundle-20261101-r0\ntzdata-2026c-r1\n',
      );
      await writeFile(path.join(target, 'piped-scan.txt'), report());
    }
    await writeFile(path.join(dist, 'piped-plugins.tar.gz'), 'official plugin fixture');
    const prepared = path.join(dist, 'prepared');
    const invoke = async (mode, changes = {}, args) => {
      await writeFile(output, '');
      return spawnSync(
        process.execPath,
        [
          path.join(root, 'web/scripts/release-artifacts-cli.mjs'),
          ...(args || [mode, mode === 'prepare' ? dist : prepared]),
        ],
        {
          cwd: directory,
          encoding: 'utf8',
          timeout: 15000,
          env: {
            ...env,
            ...environment(),
            GITHUB_SHA: actualCommit,
            GITHUB_OUTPUT: output,
            PATH: `${bin}${path.delimiter}${process.env.PATH}`,
            NODE_OPTIONS: `--import=${preload}`,
            TEST_DATABASE: database,
            TEST_PROVENANCE: api,
            TEST_CALLS: calls,
            ...changes,
          },
        },
      );
    };
    let result = await invoke('prepare');
    assert.equal(result.status, 0, result.stderr);
    const receiptPath = path.join(prepared, 'build-receipt.json');
    const receipt = JSON.parse(await readFile(receiptPath, 'utf8'));
    assert.equal(receipt.commit, actualCommit);
    assert.equal(receipt.files['piped-amd64'], hash('verified amd64 fixture'));
    assert.equal(receipt.files['piped-arm64'], hash('verified arm64 fixture'));
    assert.notEqual(
      (await invoke('prepare')).status,
      0,
      'preparation may not replace existing output',
    );
    await writeFile(
      path.join(prepared, 'build-receipt.sigstore.json'),
      'fixture signature verified by gh',
    );
    result = await invoke('verify');
    assert.equal(result.status, 0, result.stderr);
    assert.equal(
      await readFile(output, 'utf8'),
      `rescan=false\nimage=ghcr.io/dj0rdj3/piped@sha256:${imageDigest}\n`,
    );
    assert.equal((await invoke('freshness')).status, 0);
    result = await invoke('verify', { GITHUB_RUN_ATTEMPT: '2', BUILD_ATTEMPT: '1' });
    assert.equal(result.status, 0, result.stderr);
    assert.notEqual(
      (await invoke('verify', { GITHUB_RUN_ATTEMPT: '2', BUILD_ATTEMPT: '2' })).status,
      0,
    );
    const newer = '2026-12-13T13:00:00Z';
    await writeFile(database, JSON.stringify({ modified: newer }));
    result = await invoke('verify');
    assert.equal(result.status, 0, result.stderr);
    assert.match(await readFile(output, 'utf8'), /^rescan=true\n/);
    const staleScanMutation = await invoke('verify', { MUTATE_FRESHNESS: '1' });
    assert.equal(staleScanMutation.status, 0, staleScanMutation.stderr);
    const mutatedOutput = await readFile(output, 'utf8');
    assert.throws(
      () => assert.match(mutatedOutput, /^rescan=true\n/),
      'the freshness regression must reject bypassed checks',
    );
    assert.notEqual(
      (await invoke('freshness')).status,
      0,
      'changed vulnerability data must block signing',
    );
    await mkdir(path.join(directory, 'test-results/release-scans'), { recursive: true });
    for (const arch of ['amd64', 'arm64']) {
      await writeFile(
        path.join(directory, `test-results/release-scans/${arch}.txt`),
        report(newer),
      );
    }
    assert.equal((await invoke('freshness', { RESCANNED: 'true' })).status, 0);
    await writeFile(database, JSON.stringify({ modified }));
    for (const name of preparedFiles) {
      const file = path.join(prepared, name);
      const bytes = await readFile(file);
      await writeFile(file, 'tampered');
      assert.notEqual((await invoke('verify')).status, 0, name);
      assert.equal(await readFile(output, 'utf8'), '');
      if (name === 'piped-amd64') {
        const hashMutation = await invoke('verify', { MUTATE_HASHES: '1' });
        assert.equal(hashMutation.status, 0, hashMutation.stderr);
        assert.throws(
          () => assert.notEqual(hashMutation.status, 0),
          'the tampering regression must reject omitted digest checks',
        );
      }
      await writeFile(file, bytes);
    }
    for (const changes of [
      { FAIL_SIGNATURE: '1' },
      { FAIL_DATABASE: '1' },
      { GITHUB_OUTPUT: '' },
      { GITHUB_SHA: '0'.repeat(40) },
      { GITHUB_REPOSITORY: 'attacker/piped' },
    ]) {
      assert.notEqual((await invoke('verify', changes)).status, 0);
      assert.equal(await readFile(output, 'utf8'), '');
    }
    const altered = JSON.parse(proof);
    altered[0].verificationResult.signature.certificate.sourceRepositoryOwnerIdentifier = '123';
    await writeFile(api, JSON.stringify(altered));
    assert.notEqual((await invoke('verify')).status, 0);
    await writeFile(api, proof);
    await writeFile(path.join(prepared, 'unexpected'), 'extra');
    assert.notEqual((await invoke('verify')).status, 0);
    await rm(path.join(prepared, 'unexpected'));
    const binary = path.join(prepared, 'piped-amd64');
    const original = await readFile(binary);
    await rm(binary);
    await symlink(receiptPath, binary);
    assert.notEqual((await invoke('verify')).status, 0, 'symlinked assets are rejected');
    await rm(binary);
    await writeFile(binary, original);
    await truncate(binary, 256 * 1024 * 1024 + 1);
    assert.notEqual((await invoke('verify')).status, 0, 'oversized assets are rejected');
    await writeFile(binary, original);
    await truncate(binary, 0);
    assert.notEqual((await invoke('verify')).status, 0, 'empty assets are rejected');
    await writeFile(binary, original);
    for (const [file, limit] of [
      [receiptPath, 65536],
      [path.join(prepared, 'build-receipt.sigstore.json'), 1024 * 1024],
    ]) {
      const content = await readFile(file);
      await truncate(file, limit + 1);
      assert.notEqual(
        (await invoke('verify')).status,
        0,
        'oversized authentication metadata is rejected',
      );
      await writeFile(file, content);
    }
    assert.notEqual((await invoke('invalid')).status, 0);
    assert.notEqual((await invoke('verify', {}, [])).status, 0);
    const requests = (await readFile(calls, 'utf8')).trim().split('\n').map(JSON.parse);
    assert.ok(requests.length > 0);
    for (const args of requests) {
      assert.deepEqual(args.slice(0, 2), ['attestation', 'verify']);
      for (const flag of [
        '--source-digest',
        '--source-ref',
        '--signer-digest',
        '--cert-identity',
        '--deny-self-hosted-runners',
      ]) {
        assert.ok(args.includes(flag), flag);
      }
      assert.ok(!args.includes('--cert-identity-regex'));
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}, 30000);

test('artifact provenance pins all certificate claims including the exact build invocation', () => {
  validateBuildProvenance(provenance(), context);
  for (const name of Object.keys(provenance()[0].verificationResult.signature.certificate)) {
    const altered = provenance();
    altered[0].verificationResult.signature.certificate[name] = 'different';
    assert.throws(() => validateBuildProvenance(altered, context), name);
  }
  for (const value of [
    [],
    [...provenance(), ...provenance()],
    {},
    [{ verificationResult: { statement: { predicateType: 'https://attacker.invalid' } } }],
  ]) {
    assert.throws(() => validateBuildProvenance(value, context));
  }
});

test('the published manifest must name exactly the authenticated assets and preserve updater metadata', () => {
  const files = {
    'dependency-inventory.spdx.json': hash('inventory'),
    'piped-amd64': hash('amd64'),
    'piped-arm64': hash('arm64'),
    'piped-plugins.tar.gz': hash('plugins'),
  };
  const manifest = {
    format: 1,
    version: 'v1.2.3',
    commit,
    schema: 'b'.repeat(64),
    image: `ghcr.io/dj0rdj3/piped@sha256:${'a'.repeat(64)}`,
    assets: files,
  };
  validatePreparedManifest(manifest, context, files);
  for (const change of [
    { format: 2 },
    { version: 'v1.2.4' },
    { commit: '0'.repeat(40) },
    { schema: 'b'.repeat(63) },
    { image: 'ghcr.io/attacker/piped@sha256:' + 'a'.repeat(64) },
    { extra: true },
    { assets: { ...files, 'piped-amd64': hash('different binary') } },
    { assets: { ...files, '../unexpected': hash('extra') } },
    { assets: { 'piped-amd64': files['piped-amd64'] } },
  ]) {
    assert.throws(() => validatePreparedManifest({ ...manifest, ...change }, context, files));
  }
});

test('database freshness reads are bounded, fail closed and cannot redirect to another authority', async () => {
  const fetchDatabase = async (url, options) => {
    assert.equal(url, 'https://vuln.go.dev/index/db.json');
    assert.equal(options.redirect, 'error');
    assert.equal(options.headers['Cache-Control'], 'no-cache');
    assert.equal(options.signal.aborted, false);
    return new Response(JSON.stringify({ modified }));
  };
  assert.equal(await currentDatabase(fetchDatabase), modified);
  for (const response of [
    new Response('unavailable', { status: 503 }),
    new Response(null),
    new Response('x'.repeat(4097)),
    new Response('{'),
    new Response('{}'),
    new Response(new Uint8Array([255])),
  ]) {
    await assert.rejects(currentDatabase(async () => response));
  }
  await assert.rejects(
    currentDatabase(async () => {
      throw new Error('network unavailable');
    }),
    /network unavailable/,
  );
});

describe('the real release Bake graph', () => {
  let rendered;

  // Docker setup has its own existing bound; graph assertions use the normal test deadline.
  beforeAll(() => {
    const result = spawnSync(
      'docker',
      ['buildx', 'bake', '--file', 'release.bake.hcl', '--print', 'release'],
      {
        cwd: root,
        encoding: 'utf8',
        timeout: 20000,
        env: { ...process.env, RELEASE_TAG: 'v1.2.3', SOURCE_COMMIT: commit },
      },
    );
    assert.equal(result.error, undefined);
    assert.equal(result.status, 0, result.stderr);
    rendered = result.stdout;
  }, 20000);

  test('the actual Bake graph shares checked release stages and cannot tag public images during preparation', () => {
    const bake = JSON.parse(rendered);
    assert.deepEqual(bake.group.release.targets.sort(), ['binaries', 'image', 'plugins']);
    for (const name of ['binaries', 'image']) {
      const target = bake.target[name];
      assert.equal(target.context, '.');
      assert.equal(target.dockerfile, 'Dockerfile');
      assert.deepEqual(target.platforms, ['linux/amd64', 'linux/arm64']);
      assert.deepEqual(target['no-cache-filter'], ['checked']);
      assert.equal(target.args.PIPED_VERSION, 'v1.2.3');
    }
    assert.equal(bake.target.binaries.target, 'binary');
    assert.equal(bake.target.image.target, 'runtime');
    assert.equal(bake.target.image.labels['org.opencontainers.image.revision'], commit);
    assert.equal(bake.target.image.output[0].type, 'image');
    assert.equal(bake.target.image.output[0].name, 'ghcr.io/dj0rdj3/piped');
    assert.equal(bake.target.image.output[0]['push-by-digest'], 'true');
    assert.equal(bake.target.image.output[0].push, 'true');
  });
});

test('binary and container exports use the same verified executable and keep the runtime non-root', async () => {
  const source = await readFile(path.join(root, 'Dockerfile'), 'utf8');
  const binary = source.split('FROM scratch AS binary\n')[1].split('FROM scratch AS runtime\n')[0];
  const runtime = source.split('FROM scratch AS runtime\n')[1];
  assert.match(binary, /^COPY --from=verified \/out\/piped \/piped$/m);
  assert.match(runtime, /^COPY --from=verified \/out\/piped \/usr\/local\/bin\/piped$/m);
  assert.match(runtime, /^USER 10001:10001$/m);
  assert.match(runtime, /^HEALTHCHECK .+"healthcheck"\]$/m);
  assert.doesNotMatch(runtime, /piped-scan\.txt|build-receipt/);
});

test('the Docker scanner preserves failures and its observed database metadata instead of trusting cached success', async () => {
  const dockerfile = await readFile(path.join(root, 'Dockerfile'), 'utf8');
  const run = dockerfile
    .match(/ {4}scan_status=0;[\s\S]*?exit "\$scan_status"/)[0]
    .replace(/\\\n/g, '');
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-scan-status-'));
  try {
    for (const status of [0, 1, 3]) {
      const script = `go() { printf '%s' 'scanner output'; return ${status}; }\ncat() { command cat "$@"; }\n${run.replaceAll('/out/piped-scan.txt', path.join(directory, 'scan.txt')).replace('$(cat scripts/govulncheck.version)', scanner)}`;
      const result = spawnSync('sh', ['-c', script], {
        cwd: root,
        encoding: 'utf8',
        timeout: 5000,
      });
      assert.equal(result.status, status);
      assert.equal(result.stdout, 'scanner output');
      assert.equal(await readFile(path.join(directory, 'scan.txt'), 'utf8'), 'scanner output');
    }
    const failedRead = spawnSync(
      'sh',
      [
        '-c',
        `go() { return 0; }\ncat() { return 1; }\n${run.replaceAll('/out/piped-scan.txt', path.join(directory, 'scan.txt')).replace('$(cat scripts/govulncheck.version)', scanner)}`,
      ],
      { cwd: root },
    );
    assert.notEqual(failedRead.status, 0);
    assert.match(dockerfile, /COPY --from=checked \/out\/piped-scan\.txt \/piped-scan\.txt/);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
