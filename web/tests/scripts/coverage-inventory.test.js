import assert from 'node:assert/strict';
import { mkdtemp, mkdir, rm, writeFile, symlink } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { test } from 'vitest';
import { applicationSources, verifyCoverageInventory } from '../../scripts/coverage-inventory.js';

test('the source inventory includes unimported JavaScript, TypeScript and Vue files and rejects omitted coverage', async (t) => {
  const directory = await mkdtemp(path.join(tmpdir(), 'piped-coverage-inventory-'));
  t.onTestFinished(() => rm(directory, { recursive: true, force: true }));
  await mkdir(path.join(directory, 'nested'));
  const js = path.join(directory, 'startup.js');
  const ts = path.join(directory, 'domain.ts');
  await writeFile(ts, 'export const answer: number = 42;');
  await writeFile(
    path.join(directory, 'contracts.d.ts'),
    'export interface Contract { id: string }',
  );
  const vue = path.join(directory, 'nested', 'Unused.vue');
  await writeFile(js, 'export const value = 1;');
  await writeFile(vue, '<template><p>Unused</p></template>');
  await writeFile(path.join(directory, 'style.css'), 'p { color: red; }');
  const sources = await applicationSources(directory);
  assert.deepEqual(sources, [vue, js, ts].sort());
  assert.throws(() => verifyCoverageInventory(sources, { [js]: {} }), /Unused.vue/);
  const zeroCoverage = { [ts]: { s: { 0: 0 } }, [js]: { s: { 0: 1 } }, [vue]: { s: { 0: 0 } } };
  assert.equal(verifyCoverageInventory(sources, zeroCoverage), 3);
  assert.throws(
    () =>
      verifyCoverageInventory(sources, { ...zeroCoverage, [path.join(directory, 'test.js')]: {} }),
    /Unexpected/,
  );
  await symlink(js, path.join(directory, 'alias.js'));
  await assert.rejects(applicationSources(directory), /symbolic link/);
});
