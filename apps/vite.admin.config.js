import { join } from 'node:path';
import { defineConfig, mergeConfig } from 'vite';
import app from './vite.config.js';

// The bundle of the admin host: the same rules, files of its own. The members'
// pages hold nothing of it.
export default defineConfig(mergeConfig(app, {
  root: join(import.meta.dirname, 'admin'),
  publicDir: join(import.meta.dirname, 'public'),
  build: { outDir: join(import.meta.dirname, 'dist/admin') },
}));
