import { svelte } from '@sveltejs/vite-plugin-svelte';
import { defineConfig } from 'vitest/config';

// The page app builds into internal/webui/dist, which bench-web embeds. Its
// Content-Security-Policy allows no inline script or style and no data:
// fonts, so every asset is its own hashed file and no CSS is injected.
export default defineConfig({
  plugins: [svelte({ emitCss: true, compilerOptions: { css: 'external' } })],
  resolve: process.env.VITEST ? { conditions: ['browser'] } : undefined,
  build: {
    outDir: '../../internal/webui/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    assetsInlineLimit: 0,
    cssCodeSplit: false,
    sourcemap: false,
    modulePreload: { polyfill: false },
    reportCompressedSize: false,
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.ts'],
    setupFiles: ['src/test/setup.ts'],
  },
});
