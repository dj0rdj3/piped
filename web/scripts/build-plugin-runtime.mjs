import assert from 'node:assert/strict';
import { build } from 'vite';

const definitions = {
  'process.env.NODE_ENV': JSON.stringify('production'),
  __VUE_OPTIONS_API__: true,
  __VUE_PROD_DEVTOOLS__: false,
  __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: false,
};

const worker = await build({
  configFile: false,
  define: definitions,
  build: {
    write: false,
    lib: {
      entry: 'src/features/plugins/remote-view-worker-entry.ts',
      name: 'PipedPluginWorker',
      formats: ['iife'],
    },
  },
});
assert.ok(Array.isArray(worker) && worker.length === 1 && 'output' in worker[0]);
const script = worker[0].output.find((output) => output.type === 'chunk' && output.isEntry);
assert.ok(script, 'plugin worker entry is missing');
const renderer = await build({
  configFile: false,
  define: { ...definitions, __PIPED_PLUGIN_WORKER__: JSON.stringify(script.code) },
  build: {
    emptyOutDir: false,
    lib: {
      entry: 'src/features/plugins/remote-view-runtime.ts',
      name: 'PipedPluginView',
      formats: ['iife'],
      fileName: () => 'plugin-runtime.js',
    },
  },
});
assert.ok(Array.isArray(renderer) && renderer.length === 1 && 'output' in renderer[0]);
const runtime = renderer[0].output.find((output) => output.type === 'chunk' && output.isEntry);
assert.ok(
  runtime && !/<\/script/i.test(runtime.code),
  'runtime must be safe to embed in a script element',
);
