import assert from 'node:assert/strict';
import { TextDecoder } from 'node:util';

export const preparedFiles = [
  'piped-amd64',
  'piped-arm64',
  'piped-plugins.tar.gz',
  'dependency-inventory.spdx.json',
  'release-manifest.json',
  'piped-amd64.scan.txt',
  'piped-arm64.scan.txt',
];

export function releaseContext(environment, commit) {
  assert.equal(environment.GITHUB_REPOSITORY, 'dj0rdj3/piped');
  assert.equal(environment.GITHUB_EVENT_NAME, 'push');
  assert.equal(environment.GITHUB_REF, `refs/tags/${environment.RELEASE_TAG}`);
  assert.match(
    environment.RELEASE_TAG,
    /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*)?$(?![\s\S])/,
  );
  assert.ok(environment.RELEASE_TAG.length <= 128);
  assert.match(commit, /^[a-f0-9]{40}$(?![\s\S])/);
  for (const value of [environment.GITHUB_RUN_ID, environment.GITHUB_RUN_ATTEMPT]) {
    assert.match(value, /^[1-9][0-9]{0,19}$(?![\s\S])/);
  }
  const attempt = environment.BUILD_ATTEMPT || environment.GITHUB_RUN_ATTEMPT;
  assert.match(attempt, /^[1-9][0-9]{0,19}$(?![\s\S])/);
  assert.ok(BigInt(attempt) <= BigInt(environment.GITHUB_RUN_ATTEMPT));
  return {
    version: environment.RELEASE_TAG,
    commit,
    run: environment.GITHUB_RUN_ID,
    attempt,
  };
}

export function databaseRevision(value) {
  assert.equal(typeof value, 'string');
  assert.match(value, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$(?![\s\S])/);
  assert.ok(Number.isFinite(Date.parse(value)), 'invalid vulnerability database revision');
  assert.equal(new Date(value).toISOString().slice(0, 19), value.slice(0, 19));
  const fraction = value.slice(19, -1).replace(/0+$/, '').replace(/\.$/, '');
  return `${value.slice(0, 19)}${fraction}Z`;
}

export function scanMetadata(text, scanner) {
  const single = (pattern) => {
    const matches = [...text.matchAll(pattern)];
    assert.equal(matches.length, 1, 'missing or ambiguous binary scan metadata');
    return matches[0][1];
  };
  assert.equal(single(/^Scanner: (.+)$/gm), `govulncheck@${scanner}`);
  assert.equal(single(/^DB: (.+)$/gm), 'https://vuln.go.dev');
  const modified = single(
    /^DB updated: (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d{1,9})?) \+0000 UTC$/gm,
  );
  return databaseRevision(`${modified.replace(' ', 'T')}Z`);
}

export function validateReceipt(receipt, context) {
  assert.deepEqual(Object.keys(receipt).sort(), [
    'attempt',
    'commit',
    'files',
    'format',
    'run',
    'version',
  ]);
  assert.equal(receipt.format, 1);
  for (const name of ['version', 'commit', 'run', 'attempt']) {
    assert.equal(receipt[name], context[name], `prepared release ${name} mismatch`);
  }
  assert.deepEqual(Object.keys(receipt.files).sort(), [...preparedFiles].sort());
  for (const digest of Object.values(receipt.files)) {
    assert.match(digest, /^[a-f0-9]{64}$(?![\s\S])/);
  }
}

export function validatePreparedManifest(manifest, context, files) {
  assert.deepEqual(Object.keys(manifest).sort(), [
    'assets',
    'commit',
    'format',
    'image',
    'schema',
    'version',
  ]);
  assert.equal(manifest.format, 1);
  assert.equal(manifest.version, context.version);
  assert.equal(manifest.commit, context.commit);
  assert.match(manifest.schema, /^[a-f0-9]{64}$(?![\s\S])/);
  assert.match(manifest.image, /^ghcr\.io\/dj0rdj3\/piped@sha256:[a-f0-9]{64}$(?![\s\S])/);
  assert.deepEqual(Object.keys(manifest.assets).sort(), [
    'dependency-inventory.spdx.json',
    'piped-amd64',
    'piped-arm64',
    'piped-plugins.tar.gz',
  ]);
  for (const [name, digest] of Object.entries(manifest.assets)) {
    assert.equal(digest, files[name], `release manifest does not match the prepared ${name}`);
  }
}

export function validateBuildProvenance(results, context) {
  assert.ok(
    Array.isArray(results) && results.length === 1,
    'expected one verified build attestation',
  );
  const verified = results[0].verificationResult;
  assert.equal(verified.statement.predicateType, 'https://slsa.dev/provenance/v1');
  const workflow = `https://github.com/dj0rdj3/piped/.github/workflows/release.yml@refs/tags/${context.version}`;
  const certificate = verified.signature.certificate;
  const expected = {
    subjectAlternativeName: workflow,
    issuer: 'https://token.actions.githubusercontent.com',
    buildSignerURI: workflow,
    buildSignerDigest: context.commit,
    runnerEnvironment: 'github-hosted',
    sourceRepositoryURI: 'https://github.com/dj0rdj3/piped',
    sourceRepositoryDigest: context.commit,
    sourceRepositoryRef: `refs/tags/${context.version}`,
    sourceRepositoryIdentifier: '1470841029',
    sourceRepositoryOwnerURI: 'https://github.com/dj0rdj3',
    sourceRepositoryOwnerIdentifier: '51521841',
    buildConfigURI: workflow,
    buildConfigDigest: context.commit,
    buildTrigger: 'push',
    runInvocationURI: `https://github.com/dj0rdj3/piped/actions/runs/${context.run}/attempts/${context.attempt}`,
    sourceRepositoryVisibilityAtSigning: 'public',
  };
  for (const [name, value] of Object.entries(expected)) {
    assert.equal(certificate[name], value, `unexpected build certificate ${name}`);
  }
}

export async function currentDatabase(fetchDatabase = fetch) {
  const response = await fetchDatabase('https://vuln.go.dev/index/db.json', {
    redirect: 'error',
    signal: globalThis.AbortSignal.timeout(15000),
    headers: { 'Cache-Control': 'no-cache' },
  });
  assert.ok(response.ok && response.body, 'vulnerability database revision unavailable');
  const reader = response.body.getReader();
  const decoder = new TextDecoder('utf-8', { fatal: true });
  let size = 0;
  let text = '';
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }
      size += value.byteLength;
      assert.ok(size <= 4096, 'vulnerability database metadata exceeds limit');
      text += decoder.decode(value, { stream: true });
    }
  } finally {
    await reader.cancel();
  }
  text += decoder.decode();
  return databaseRevision(JSON.parse(text).modified);
}
