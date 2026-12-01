import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { build } from 'vite';

const webRoot = fileURLToPath(new URL('../', import.meta.url));
const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-'));
const testProbe = path.join(webRoot, 'tests/support', 'tailwind-' + path.basename(fixture) + '.js');

try {
  await mkdir(path.join(fixture, 'src'));
  await writeFile(
    path.join(fixture, 'index.html'),
    '<!doctype html><html><body class="min-w-80"><div id="app"></div><script type="module" src="/main.js"></script></body></html>',
  );
  await writeFile(
    path.join(fixture, 'main.js'),
    "import { createApp } from 'vue'; import App from './src/App.vue'; import './src/style.css'; createApp(App).mount('#app');",
  );
  await writeFile(
    path.join(fixture, 'src/App.vue'),
    `
<script setup>
import { ShieldCheck } from '@lucide/vue';
</script>
<template><main class="font-bold"><ShieldCheck />Toolchain smoke test</main></template>
`,
  );
  await writeFile(
    path.join(fixture, 'src/style.css'),
    await readFile(path.join(webRoot, 'src/style.css'), 'utf8'),
  );

  await build({
    configFile: path.join(webRoot, 'vite.config.js'),
    root: fixture,
    logLevel: 'warn',
  });

  const assets = path.join(fixture, 'dist', 'assets');
  const files = await readdir(assets);
  assert(
    files.some((file) => file.endsWith('.js')),
    'Vue and Lucide must produce JavaScript',
  );
  const cssFiles = files.filter((file) => file.endsWith('.css'));
  const css = (
    await Promise.all(cssFiles.map((file) => readFile(path.join(assets, file), 'utf8')))
  ).join('\n');
  assert(css.includes('.font-bold'), 'Tailwind must generate the requested utility');
  assert(css.includes('.min-w-80'), 'Entry-document utilities must remain available');
  // Test/support tokens must not become application CSS. Build the real app
  // with an unimported test probe, preserving both the source and entry document.
  await writeFile(testProbe, "export const fixtureClass = 'bg-[#123abc]';\n", { flag: 'wx' });
  const applicationOutput = path.join(fixture, 'application');
  await build({
    configFile: path.join(webRoot, 'vite.config.js'),
    root: webRoot,
    logLevel: 'warn',
    build: { outDir: applicationOutput },
  });
  const applicationAssets = path.join(applicationOutput, 'assets');
  const applicationCSS = (
    await Promise.all(
      (await readdir(applicationAssets))
        .filter((name) => name.endsWith('.css'))
        .map((name) => readFile(path.join(applicationAssets, name), 'utf8')),
    )
  ).join('\n');
  assert(
    !applicationCSS.includes('#123abc'),
    'Unimported test fixtures leaked into application CSS',
  );
  console.log('Frontend tooling verified: Vue, Lucide, Tailwind, and Vite compile together.');
} finally {
  await rm(testProbe, { force: true });
  await rm(fixture, { recursive: true, force: true });
}
