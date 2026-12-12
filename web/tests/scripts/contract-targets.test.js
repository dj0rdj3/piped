import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import { test } from 'vitest';
import { faultCases } from './contract-faults.js';

test('every curated fault still identifies one current source boundary', async () => {
  const names = new Set();
  for (const fixture of faultCases) {
    assert.equal(names.has(fixture.name), false, `duplicate fault: ${fixture.name}`);
    names.add(fixture.name);
    const source = await readFile(path.resolve('..', fixture.source), 'utf8');
    assert.equal(
      source.split(fixture.before).length - 1,
      1,
      `${fixture.name}: stale or ambiguous source boundary`,
    );
    assert.notEqual(fixture.before, fixture.after, `${fixture.name}: fault changes nothing`);
  }
});
