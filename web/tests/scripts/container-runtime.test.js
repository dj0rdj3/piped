import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { spawnSync } from 'node:child_process';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { test } from 'vitest';

const dockerfile = await readFile(path.resolve('../Dockerfile'), 'utf8');
const quote = (value) => "'" + value.replaceAll("'", "'\\''") + "'";

test('container build inputs use immutable digests and export the actual CA/timezone inventory', () => {
  assert.match(dockerfile, /^# syntax=docker\/dockerfile:1@sha256:[a-f0-9]{64}$/m);
  for (const name of ['NODE', 'GO']) {
    assert.match(dockerfile, new RegExp(`^ARG ${name}_DIGEST=sha256:[a-f0-9]{64}$`, 'm'));
    assert.ok(dockerfile.includes(`-alpine@\${${name}_DIGEST} AS `));
  }
  assert.match(dockerfile, /^COPY --from=build \/runtime-packages.txt \/runtime-packages.txt$/m);
  assert.match(
    dockerfile,
    /^COPY --from=build \/runtime-packages.txt \/.piped-runtime-packages.txt$/m,
  );
});

test('the actual Docker inventory command fails on missing, duplicate or malformed installed package records', async (t) => {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-apk-inventory-'));
  t.onTestFinished(() => rm(directory, { recursive: true, force: true }));
  const apk = path.join(directory, 'apk');
  // apk-tools 3 documents list --manifest as NAME VERSION. Its info command
  // instead returns descriptions, URLs and sizes, without the required versions.
  await writeFile(
    apk,
    '#!/bin/sh\ncase "$*" in\n"add --no-cache ca-certificates tzdata") exit "$PIPED_APK_ADD_STATUS";;\n"list --installed --manifest ca-certificates ca-certificates-bundle tzdata") cat "$PIPED_APK_MANIFEST";;\n*) printf "%s\\n" "ca-certificates: Common CA certificates PEM files from Mozilla" "tzdata: Timezone data";;\nesac\n',
    { mode: 0o700 },
  );
  const match = dockerfile.match(/^RUN apk add[^\n]*(?:\n {4}[^\n]*)*/m);
  assert.ok(match, 'container package installation command is missing');
  const raw = path.join(directory, 'raw');
  const output = path.join(directory, 'inventory');
  const manifest = path.join(directory, 'manifest');
  const command = match[0]
    .replace(/^RUN /, '')
    .replaceAll('/runtime-packages.raw', quote(raw))
    .replaceAll('/runtime-packages.txt', quote(output));
  const valid =
    'ca-certificates 20261101-r0\nca-certificates-bundle 20261101-r0\ntzdata 2026c-r1\n';
  for (const [contents, addStatus, succeeds] of [
    [valid, '0', true],
    [valid, '1', false],
    ['', '0', false],
    ['ca-certificates 20261101-r0\ntzdata 2026c-r1\n', '0', false],
    [valid.replace('ca-certificates-bundle', 'ca-certificates'), '0', false],
    [valid.replace('tzdata', 'unrelated-package'), '0', false],
    [valid + 'unexpected field count\n', '0', false],
    ['ca-certificates: description\ntzdata: Timezone data\n', '0', false],
  ]) {
    await rm(output, { force: true });
    await writeFile(manifest, contents);
    const result = spawnSync('sh', ['-c', command], {
      encoding: 'utf8',
      env: {
        ...process.env,
        PATH: directory + ':' + process.env.PATH,
        PIPED_APK_MANIFEST: manifest,
        PIPED_APK_ADD_STATUS: addStatus,
      },
    });
    assert.equal(result.status === 0, succeeds, result.stderr);
    if (succeeds) {
      assert.equal(
        await readFile(output, 'utf8'),
        'ca-certificates-20261101-r0\nca-certificates-bundle-20261101-r0\ntzdata-2026c-r1\n',
      );
      await assert.rejects(readFile(raw), { code: 'ENOENT' });
    }
  }
});
