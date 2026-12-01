import assert from 'node:assert/strict';
import { test } from 'vitest';
import { resourceRequest } from './resources.js';

test('read fixtures reject unknown routes, external origins and undeclared mutations', async () => {
  for (const path of [
    'hosts',
    '/host',
    '/users/unknown',
    '//outside.invalid/hosts',
    'https://outside.invalid/hosts',
  ]) {
    await assert.rejects(resourceRequest(path), /Unexpected fixture/);
  }
  for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) {
    await assert.rejects(resourceRequest('/hosts', { method }), /Unexpected fixture mutation/);
  }
});

test('read fixtures contain only the requested resource and isolate changes between tests', async () => {
  const first = await resourceRequest('/hosts?limit=20');
  assert.deepEqual(Object.keys(first).sort(), ['hosts', 'page', 'tags']);
  assert.equal(first.page.total, 1);
  first.hosts[0].tags.push('modified-by-test');
  first.hosts.length = 0;
  const next = await resourceRequest('/hosts');
  assert.equal(next.hosts.length, 1);
  assert.deepEqual(next.hosts[0].tags, ['test']);
  const users = await resourceRequest('/users');
  assert.equal(users.page.total, 2);
});
