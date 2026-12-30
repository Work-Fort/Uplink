// SPDX-License-Identifier: Apache-2.0
import { federation } from '@module-federation/vite';
import solid from '@solidjs/vite-plugin';
import { defineConfig } from 'vite';

// `pnpm dev` sends the API's requests to a running Uplink.
const uplink = process.env.UPLINK_URL ?? 'http://127.0.0.1:17600';

export default defineConfig({
  plugins: [
    solid(),
    federation({
      name: 'uplink',
      filename: 'remoteEntry.js',
      exposes: { './index': './src/index.tsx' },
      // Scope shares its copy of the components. Solid isn't shared: each
      // remote brings its own.
      shared: { '@voidable/ui': { singleton: true, import: false } },
      dts: false,
    }),
  ],
  server: { proxy: { '/v1': { target: uplink, changeOrigin: true, ws: true } } },
  // The files are served under /ui/, and by Scope's proxy under another path.
  base: './',
  build: { target: 'esnext', outDir: 'dist', emptyOutDir: true },
});
