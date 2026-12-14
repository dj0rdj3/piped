import assert from 'node:assert/strict';
import { setTimeout } from 'node:timers/promises';

export async function runLocalPool(
  jobs,
  limits,
  execute,
  { signal, availableMemory, event = () => {} } = {},
) {
  assert.ok(
    Number.isInteger(limits.jobs) && limits.jobs > 0 && limits.budget > 0 && limits.reserve >= 0,
  );
  const definitions = new Map(jobs.map((job) => [job.id, job]));
  assert.equal(definitions.size, jobs.length, 'Duplicate local job.');
  const checked = new Set();
  const check = (id, visiting = new Set()) => {
    assert.ok(definitions.has(id) && !visiting.has(id), 'Invalid local job dependency.');
    if (checked.has(id)) {
      return;
    }
    const job = definitions.get(id);
    assert.ok(Number.isInteger(job.memory) && job.memory > 0);
    visiting.add(id);
    for (const dependency of job.needs) {
      check(dependency, visiting);
    }
    visiting.delete(id);
    checked.add(id);
  };
  for (const job of jobs) {
    check(job.id);
  }
  const results = new Map();
  const active = new Map();
  let reserved = 0;
  while (results.size < jobs.length || active.size) {
    for (const job of jobs) {
      if (results.has(job.id) || active.has(job.id)) {
        continue;
      }
      if (signal?.aborted || job.needs.some((id) => results.has(id) && !results.get(id).ok)) {
        results.set(job.id, { ok: false, blocked: true });
        event('blocked', job);
        continue;
      }
      if (!job.needs.every((id) => results.get(id)?.ok)) {
        continue;
      }
      const memory = Math.min(job.memory * 1024 ** 2, limits.budget);
      const available = availableMemory ? availableMemory() : Infinity;
      if (
        active.size >= limits.jobs ||
        reserved + memory > limits.budget ||
        (active.size && available < limits.reserve + memory)
      ) {
        continue;
      }
      if (available < 768 * 1024 ** 2) {
        results.set(job.id, { ok: false, error: 'Available RAM became too low to continue.' });
        event('failed', job);
        continue;
      }
      reserved += memory;
      event('started', job);
      const running = Promise.resolve()
        .then(() => execute(job, signal))
        .then(
          (result) => results.set(job.id, result),
          (error) => results.set(job.id, { ok: false, error: String(error) }),
        )
        .finally(() => {
          reserved -= memory;
          active.delete(job.id);
          event(results.get(job.id).ok ? 'passed' : 'failed', job);
        });
      active.set(job.id, running);
    }
    if (active.size) {
      await Promise.race([...active.values(), setTimeout(200)]);
    }
  }
  return Object.fromEntries(results);
}
