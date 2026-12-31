import { svelte } from '@sveltejs/vite-plugin-svelte';
import { defineConfig } from 'vite';

// The bundle of the application host (docs/decisions/site.md, "The
// applications' files"). Its policy allows files of its own host alone, so
// nothing is written into the page itself: no inlined asset, no inline
// script, and no loader for browsers that have no modules.
export default defineConfig({
  root: import.meta.dirname,
  base: '/',
  plugins: [svelte()],
  build: {
    outDir: 'dist/app',
    emptyOutDir: true,
    assetsDir: 'assets',
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
  },
});
