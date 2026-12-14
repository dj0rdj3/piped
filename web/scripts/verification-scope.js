import assert from 'node:assert/strict';

export function fullVerificationMatrix() {
  return [
    { suite: 'quality', command: 'make check-static test-frontend' },
    { suite: 'production', command: 'make test-production' },
    { suite: 'development', command: 'make test-development' },
    { suite: 'race-production', command: 'make test-race-production' },
    { suite: 'race-development', command: 'make test-race-development' },
    { suite: 'coverage', command: 'make coverage-all' },
    { suite: 'browsers', command: 'make check-plugin-browser' },
    { suite: 'updates', command: 'make check-update-integration' },
    { suite: 'capacity', command: 'make check-capacity' },
    {
      suite: 'artifacts',
      command: 'make build build-dev lint-docker && npm --prefix web run site:build',
    },
    { suite: 'install', command: 'make check-install' },
  ];
}

export function verificationMatrix(paths, verifiedParent) {
  const full = fullVerificationMatrix();
  if (!verifiedParent || paths.length === 0) {
    return full;
  }
  const selected = new Set();
  for (const file of paths) {
    if (
      /[\r\n\0]/.test(file) ||
      file.startsWith('/') ||
      file.split('/').some((part) => part === '.' || part === '..') ||
      /\.(?:go|wasm|c|h|rs)$/.test(file)
    ) {
      return full;
    }
    if (
      /^docs\/.+\.md$|^web\/site\/.+\.(?:html|css|svg|png|jpg|webp|ico|js)$|^(?:README|DEV|REQUIREMENTS|SECURITY)\.md$|^\.github\/workflows\/pages\.yml$/.test(
        file,
      )
    ) {
      selected.add('docs');
      if (file.startsWith('web/site/') && file.endsWith('.js')) {
        selected.add('frontend');
      }
    } else if (
      /^web\/(?:src|tests\/(?:src|support))\/.+\.(?:[cm]?[jt]s|vue|css|json|svg|png|webp|ico)$/.test(
        file,
      ) ||
      file === 'web/index.html'
    ) {
      selected.add('frontend');
      selected.add('browsers');
      selected.add('artifacts');
    } else if (
      /^web\/(?:scripts\/(?:release-artifacts|release-metadata|verification-scope)(?:-cli)?\.(?:js|mjs)|tests\/scripts\/(?:release-artifacts|release-metadata|release-gates|verification-scope)\.test\.js)$|^\.github\/workflows\/(?:release|verify|promote-release-image)\.yml$/.test(
        file,
      )
    ) {
      selected.add('frontend');
    } else {
      return full;
    }
  }
  const commands = {
    frontend:
      'npm --prefix web run lint && npm --prefix web run format:check && npm --prefix web run test:coverage && npm --prefix web run check:tooling',
    docs: 'npm --prefix web run site:build',
  };
  return [...selected].map(
    (suite) => full.find((item) => item.suite === suite) || { suite, command: commands[suite] },
  );
}

export function trustedMainVerification(runs, sha) {
  assert.match(sha, /^[a-f0-9]{40}$(?![\s\S])/);
  assert.ok(Array.isArray(runs), 'invalid verification response');
  const matching = runs.filter(
    (run) =>
      Number.isSafeInteger(run.id) &&
      run.id > 0 &&
      run.path === '.github/workflows/verify.yml' &&
      run.event === 'push' &&
      run.head_branch === 'main' &&
      run.head_sha === sha &&
      run.repository?.id === 1470841029 &&
      run.head_repository?.id === 1470841029 &&
      run.repository?.owner?.id === 51521841,
  );
  return matching.sort((left, right) => right.id - left.id)[0];
}

export async function awaitMainVerification(sha, lookup, pause, attempts = 720) {
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    const run = trustedMainVerification(await lookup(sha), sha);
    if (run?.status === 'completed') {
      assert.equal(run.conclusion, 'success', 'main verification did not pass');
      return { reuse: true, commit: sha, run: run.id };
    }
    if (!run && attempt >= 3) {
      return { reuse: false, commit: '', run: null };
    }
    await pause();
  }
  throw new Error('main verification did not finish within the release wait budget');
}
