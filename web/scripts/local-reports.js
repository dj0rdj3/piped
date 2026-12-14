import assert from 'node:assert/strict';
import { lstat, mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { hash, replaceFile } from './local-workspace.js';

export async function retainReports(directory, reports, job, names, required) {
  assert.match(job, /^[a-z][a-z0-9-]*$(?![\s\S])/);
  const retained = [];
  for (const name of names) {
    assert.ok(
      name &&
        name !== '.' &&
        !path.isAbsolute(name) &&
        name === path.normalize(name) &&
        !name.split(path.sep).includes('..'),
      'Invalid report path.',
    );
    const input = path.join(directory, 'test-results', name);
    let data;
    try {
      assert.ok(
        (await lstat(path.join(directory, 'test-results'))).isDirectory(),
        'Report directory cannot be a symlink.',
      );
      assert.ok(
        (await lstat(path.dirname(input))).isDirectory(),
        'Report directory cannot be a symlink.',
      );
      const info = await lstat(input);
      assert.ok(
        info.isFile() && info.size > 0 && info.size <= 16 * 1024 ** 2,
        'Report must be a bounded regular file.',
      );
      data = await readFile(input);
      assert.equal(data.length, info.size, 'Report changed while it was read.');
    } catch (error) {
      if (!required && error.code === 'ENOENT') {
        continue;
      }
      throw error;
    }
    const artifact = path.join('artifacts', job, name);
    const output = path.join(reports, artifact);
    await mkdir(path.dirname(output), { recursive: true });
    await writeFile(output, data, { flag: 'wx', mode: 0o600 });
    retained.push({ name, artifact, digest: hash(data) });
  }
  return retained;
}

export async function publishReports(directory, reports, jobs) {
  const files = Object.values(jobs).flatMap((job) => job.reports || []);
  assert.equal(
    new Set(files.map((file) => file.name)).size,
    files.length,
    'Duplicate report destination.',
  );
  for (const file of files) {
    await replaceFile(
      path.join(reports, file.artifact),
      path.join(directory, 'test-results', file.name),
      file.digest,
    );
  }
}
