// Curated fault checks: unchanged tests must reject broken requirements.
// Go overlays and a test-only Vite transform keep live source files untouched.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { faultCases as cases } from '../tests/scripts/contract-faults.js';
import { isolateDeploymentEnvironment } from './test-environment.js';

const root = fileURLToPath(new URL('../../', import.meta.url));
const configurationReference = await readFile(path.join(root, '.env.example'), 'utf8');
const deploymentNames = [...configurationReference.matchAll(/^([A-Z_][A-Z0-9_]*)=/gm)].map(
  (match) => match[1],
);

function replaceOnce(source, before, after) {
  assert.equal(source.split(before).length, 2, 'Fault target must match exactly once.');
  return source.replace(before, after);
}

function execute(command, args, cwd = root, environment = {}) {
  const result = spawnSync(command, args, {
    cwd,
    encoding: 'utf8',
    timeout: 180000,
    maxBuffer: 16 * 1024 * 1024,
    env: {
      ...isolateDeploymentEnvironment(process.env, deploymentNames),
      CGO_ENABLED: '0',
      ...environment,
    },
  });
  if (result.error || result.signal) {
    throw new Error(`Fault-check process failed: ${result.error?.message || result.signal}`);
  }
  return result;
}

async function goCheck(fixture, directory, mutated) {
  const replacements = {};
  const packagePath = path.join(root, fixture.package);
  const testDirectory = path.join(root, 'tests/_go', fixture.package);
  if (!fixture.package.startsWith('./tests/')) {
    for (const entry of await readdir(testDirectory)) {
      if (entry.endsWith('_test.go')) {
        replacements[path.join(packagePath, entry)] = path.join(testDirectory, entry);
      }
    }
  }
  if (mutated) {
    const filename = path.join(directory, path.basename(fixture.source));
    await writeFile(
      filename,
      replaceOnce(
        await readFile(path.join(root, fixture.source), 'utf8'),
        fixture.before,
        fixture.after,
      ),
    );
    replacements[path.join(root, fixture.source)] = filename;
  }
  const overlay = path.join(directory, 'overlay.json');
  await writeFile(overlay, JSON.stringify({ Replace: replacements }));
  const result = execute(
    'go',
    [
      'test',
      '-json',
      '-count=1',
      '-timeout=120s',
      '-run',
      '^' + fixture.test + '$',
      fixture.package,
    ],
    root,
    { GOFLAGS: `${process.env.GOFLAGS || ''} ${JSON.stringify('-overlay=' + overlay)}` },
  );
  const events = result.stdout
    .split('\n')
    .filter((line) => line.startsWith('{'))
    .map((line) => JSON.parse(line));
  const failed = events.some(
    (event) => event.Action === 'fail' && event.Test?.startsWith(fixture.test),
  );
  const passed = events.some((event) => event.Action === 'pass' && event.Test === fixture.test);
  assert.ok(
    failed || (passed && result.status === 0),
    'No test verdict; infrastructure error:\n' + result.stdout + result.stderr,
  );
  return failed;
}

async function webCheck(fixture, directory, mutated) {
  const config = path.join(directory, 'vitest.config.mjs');
  const output = path.join(directory, 'result.json');
  const source = await readFile(path.join(root, fixture.source), 'utf8');
  const replacement = mutated ? replaceOnce(source, fixture.before, fixture.after) : source;
  const configURL = pathToFileURL(path.join(root, 'web/vitest.config.js')).href;
  await writeFile(
    config,
    `import config from ${JSON.stringify(configURL)};
export default { ...config, plugins: [{ name: 'contract-fault', enforce: 'pre', transform(code, id) {
  if (id === ${JSON.stringify(path.join(root, fixture.source))}) return ${JSON.stringify(replacement)};
}}, ...config.plugins] };\n`,
  );
  const result = execute(
    process.execPath,
    [
      path.join(root, 'web/node_modules/vitest/vitest.mjs'),
      'run',
      '--config',
      config,
      fixture.file,
      '-t',
      fixture.test,
      '--reporter=json',
      '--outputFile=' + output,
    ],
    path.join(root, 'web'),
  );
  let report;
  try {
    report = JSON.parse(await readFile(output, 'utf8'));
  } catch {
    throw new Error('No test verdict; infrastructure error:\n' + result.stdout + result.stderr);
  }
  const failed = report.testResults.some((file) =>
    file.assertionResults.some(
      (test) => test.status === 'failed' && test.fullName.includes(fixture.test),
    ),
  );
  assert.ok(
    failed || (report.numPassedTests > 0 && result.status === 0),
    'No matching test verdict:\n' + result.stdout + result.stderr,
  );
  return failed;
}

const directory = await mkdtemp(path.join(tmpdir(), 'piped-test-contracts-'));
const results = [];
try {
  const requested = process.argv.slice(2);
  assert.ok(
    requested.every((name) => cases.some((fixture) => fixture.name === name)),
    'Unknown fault-check name.',
  );
  for (const fixture of cases.filter(
    (item) => !requested.length || requested.includes(item.name),
  )) {
    const check = fixture.package ? goCheck : webCheck;
    assert.equal(
      await check(fixture, directory, false),
      false,
      fixture.name + ': baseline must pass.',
    );
    const rejected = await check(fixture, directory, true);
    results.push({
      name: fixture.name,
      oracle: fixture.oracle,
      test: fixture.test,
      baseline_passed: true,
      fault_rejected: rejected,
    });
    console.log(fixture.name + ': ' + (rejected ? 'fault rejected' : 'FAULT SURVIVED'));
  }
  await mkdir(path.join(root, 'test-results'), { recursive: true });
  await writeFile(
    path.join(root, 'test-results/test-contracts.json'),
    JSON.stringify(results, null, 2) + '\n',
  );
  assert.ok(
    results.every((result) => result.fault_rejected),
    'A faulty implementation passed its contract tests.',
  );
} finally {
  await rm(directory, { recursive: true, force: true });
}
