import assert from 'node:assert/strict';
import { minimatch } from 'minimatch';
import { test } from 'vitest';

test('untrusted matcher options cannot poison later default case-sensitive matches', () => {
  // GHSA-3924-r96c-gp9w: the attack must be the first call for this pattern.
  const options = JSON.parse('{"__proto__":{"nocase":true}}');
  minimatch('CACHE-ISOLATION-REGRESSION.TXT', 'cache-isolation-regression.txt', options);
  assert.equal(
    minimatch('CACHE-ISOLATION-REGRESSION.TXT', 'cache-isolation-regression.txt'),
    false,
    'an unrelated caller must retain default case-sensitive matching',
  );
  assert.equal(minimatch('UNTOUCHED-REGRESSION.TXT', 'untouched-regression.txt'), false);
  assert.equal(minimatch('exact-regression.txt', 'exact-regression.txt'), true);
  assert.equal(
    minimatch('EXPLICIT-REGRESSION.TXT', 'explicit-regression.txt', { nocase: true }),
    true,
  );
});
