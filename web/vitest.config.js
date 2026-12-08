import { defineConfig } from 'vitest/config';
import vue from '@vitejs/plugin-vue';
import { fileURLToPath } from 'node:url';

export default defineConfig({
  root: fileURLToPath(new URL('.', import.meta.url)),
  plugins: [vue()],
  server: { fs: { allow: [fileURLToPath(new URL('..', import.meta.url))] } },
  define: { __PIPED_DEVELOPMENT__: false },
  test: {
    environment: 'jsdom',
    environmentOptions: { jsdom: { url: 'http://127.0.0.1:5173/' } },
    projects: [
      {
        test: {
          name: 'production',
          include: ['tests/**/*.test.js'],
          exclude: ['tests/src/app-development*.test.js'],
        },
      },
      {
        define: { __PIPED_DEVELOPMENT__: true },
        test: { name: 'development', include: ['tests/src/app-development*.test.js'] },
      },
    ],
    setupFiles: ['./tests/support/setup.js'],
    maxWorkers: 1,
    css: { include: [/\.css\?raw$/] },
    restoreMocks: true,
    unstubGlobals: true,
    clearMocks: true,
    coverage: {
      provider: 'v8',
      include: ['src/**/*.{js,ts,vue}', 'site/**/*.js', '../internal/httpserver/plugin-bridge.js'],
      // Declaration files contain no executable application code.
      exclude: ['src/**/*.d.ts'],
      allowExternal: true,
      reportsDirectory: '../test-results/coverage/web',
      reporter: ['text', 'json', 'json-summary', 'lcov', 'html'],
      thresholds: { lines: 100 },
    },
  },
});
