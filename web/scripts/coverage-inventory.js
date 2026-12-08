import { readdir } from 'node:fs/promises';
import path from 'node:path';

export async function applicationSources(directory) {
  const result = [];
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    const filename = path.join(directory, entry.name);
    if (entry.isDirectory()) {
      result.push(...(await applicationSources(filename)));
    } else if (
      entry.isFile() &&
      !entry.name.endsWith('.d.ts') &&
      /\.(js|ts|vue)$/.test(entry.name)
    ) {
      result.push(path.resolve(filename));
    } else if (entry.isSymbolicLink()) {
      throw new Error('Application source must not be a symbolic link: ' + filename);
    }
  }
  return result.sort();
}

export function verifyCoverageInventory(sources, coverage) {
  const expected = new Set(sources.map((filename) => path.resolve(filename)));
  const measured = new Set(Object.keys(coverage).map((filename) => path.resolve(filename)));
  const missing = [...expected].filter((filename) => !measured.has(filename));
  const unexpected = [...measured].filter((filename) => !expected.has(filename));
  if (missing.length || unexpected.length) {
    throw new Error(
      `Coverage inventory mismatch. Missing: ${missing.join(', ') || 'none'}. Unexpected: ${unexpected.join(', ') || 'none'}.`,
    );
  }
  return expected.size;
}
