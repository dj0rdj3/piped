import { realpath } from 'node:fs/promises';
import process from 'node:process';
import { runLocal } from './local-verification.js';

const [jobs, ...goals] = process.argv.slice(2);
const abort = new AbortController();
const cancel = () => abort.abort();
process.once('SIGINT', cancel);
process.once('SIGTERM', cancel);
try {
  await runLocal(await realpath(process.cwd()), goals, jobs, { signal: abort.signal });
} finally {
  process.removeListener('SIGINT', cancel);
  process.removeListener('SIGTERM', cancel);
}
