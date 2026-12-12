import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';
import { fileURLToPath } from 'node:url';
import { dirname, resolve } from 'node:path';

const webDirectory = dirname(fileURLToPath(import.meta.url));

export default defineConfig({
  root: resolve(webDirectory, 'site'),
  base: '/piped/',
  plugins: [
    tailwindcss(),
    {
      name: 'local-site-preview-policy',
      apply: 'serve',
      // Vite needs inline styles and its loopback socket for live CSS updates.
      // This hook never runs when producing the deployable static HTML.
      transformIndexHtml: (html) =>
        html
          .replace("style-src 'self';", "style-src 'self' 'unsafe-inline';")
          .replace("connect-src 'none';", "connect-src 'self' ws://127.0.0.1:5174;"),
    },
  ],
  server: {
    host: '127.0.0.1',
    port: 5174,
    strictPort: true,
    fs: { allow: [resolve(webDirectory, 'site')] },
  },
  preview: { host: '127.0.0.1', port: 4174, strictPort: true },
  build: {
    modulePreload: { polyfill: false },
    outDir: '../dist-site',
    emptyOutDir: true,
    rolldownOptions: {
      input: [
        'index.html',
        '404.html',
        'docs/index.html',
        'docs/hosts/index.html',
        'docs/jobs/index.html',
        'docs/deployment/index.html',
        'docs/configuration/index.html',
        'docs/maintenance/index.html',
        'docs/api/index.html',
        'docs/plugins/index.html',
        'docs/official-plugins/index.html',
        'docs/official-plugins/proxmox/index.html',
      ].map((page) => resolve(webDirectory, 'site', page)),
    },
  },
});
