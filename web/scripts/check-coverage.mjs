import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { applicationSources, verifyCoverageInventory } from './coverage-inventory.js';

const sources = await applicationSources(fileURLToPath(new URL('../src/', import.meta.url)));
sources.push(...(await applicationSources(fileURLToPath(new URL('../site/', import.meta.url)))));
sources.push(fileURLToPath(new URL('../../internal/httpserver/plugin-bridge.js', import.meta.url)));
const coverage = JSON.parse(
  await readFile(
    new URL('../../test-results/coverage/web/coverage-final.json', import.meta.url),
    'utf8',
  ),
);
const count = verifyCoverageInventory(sources, coverage);
console.log(
  `Coverage inventory verified: all ${count} application JavaScript/TypeScript/Vue files are included.`,
);
