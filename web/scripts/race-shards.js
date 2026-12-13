import assert from 'node:assert/strict';

const parts = ['store', 'plugins-recovery', 'remaining'];

export function raceFlags(profile, part) {
  assert.ok(profile === 'production' || profile === 'development', 'unknown race build profile');
  assert.ok(parts.includes(part), 'unknown race shard');
  return ['-race', ...(profile === 'development' ? ['-tags', 'development'] : [])];
}

export function racePackages(packages, part) {
  assert.ok(parts.includes(part), 'unknown race shard');
  assert.ok(packages.length > 0, 'race package inventory cannot be empty');
  assert.ok(packages.every((name) => /^piped\/[a-zA-Z0-9_./-]+$(?![\s\S])/.test(name)));
  assert.equal(new Set(packages).size, packages.length, 'duplicate race package');
  const groups = { store: [], 'plugins-recovery': [], remaining: [] };
  for (const name of packages) {
    if (name === 'piped/internal/store') {
      groups.store.push(name);
    } else if (name === 'piped/internal/plugins' || name === 'piped/internal/recovery') {
      groups['plugins-recovery'].push(name);
    } else {
      groups.remaining.push(name);
    }
  }
  for (const name of parts) {
    assert.ok(groups[name].length > 0, `race shard cannot be empty: ${name}`);
  }
  assert.deepEqual(Object.values(groups).flat().sort(), [...packages].sort());
  return groups[part];
}

export function expandRace(matrix) {
  assert.ok(matrix.length > 0);
  for (const profile of ['production', 'development']) {
    const matching = matrix.filter((item) => item.suite === `race-${profile}`);
    assert.ok(matching.length <= 1, 'duplicate race profile');
    if (matching.length) {
      assert.equal(matching[0].command, `make test-race-${profile}`);
    }
  }
  assert.ok(
    matrix.every(
      (item) =>
        !item.suite.startsWith('race-') ||
        item.suite === 'race-production' ||
        item.suite === 'race-development',
    ),
    'race shards must be expanded exactly once',
  );
  return matrix.flatMap((item) => {
    if (!item.suite.startsWith('race-')) {
      return [item];
    }
    const profile = item.suite.slice('race-'.length);
    return parts.map((part) => ({
      suite: `${item.suite}-${part}`,
      command: `make test-race-shard RACE_PROFILE=${profile} RACE_SHARD=${part}`,
    }));
  });
}
