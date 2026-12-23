/// <reference types="vitest/config" />
import { readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { defineConfig } from 'vite';
import type { Plugin } from 'vite';
import react from '@vitejs/plugin-react';

/**
 * Vite empties outDir before it writes a build. In web/dist that deletes the
 * committed .gitkeep, which `//go:embed all:dist` (web/embed.go) needs to
 * compile without a built panel. The file is put back after the build when
 * it was there before; a build into an outDir without one adds none.
 */
function keepDistGitkeep(): Plugin {
  let path = '';
  let kept: Buffer | null = null;
  return {
    name: 'keep-dist-gitkeep',
    apply: 'build',
    configResolved(config) {
      path = resolve(config.root, config.build.outDir, '.gitkeep');
    },
    buildStart() {
      try {
        kept = readFileSync(path);
      } catch {
        kept = null;
      }
    },
    closeBundle() {
      if (kept !== null) writeFileSync(path, kept);
    },
  };
}

// The production build is embedded into the Go binary (web/embed.go).
// The dev-server proxy exists only for optional local development.
export default defineConfig({
  plugins: [react(), keepDistGitkeep()],
  server: {
    proxy: {
      '/api': 'http://localhost:8080',
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
  },
});
