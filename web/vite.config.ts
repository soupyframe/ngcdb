// SPDX-License-Identifier: AGPL-3.0-only

// Builds src/main.tsx into one IIFE script, ../ui/react/ngcdb-react.js,
// which the Go server embeds with ui/index.html. The built file is committed,
// so building the server needs no Node; CI checks it matches the sources.
import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';

// spdx puts the licence header on the built file. It runs after
// minification, which would otherwise drop a banner comment.
function spdx(): Plugin {
  return {
    name: 'ngcdb-spdx',
    generateBundle(_opts, bundle) {
      for (const chunk of Object.values(bundle)) {
        if (chunk.type === 'chunk') {
          chunk.code = '// SPDX-License-Identifier: AGPL-3.0-only\n// Built from web/ by `npm run build`; do not edit.\n' + chunk.code;
        }
      }
    },
  };
}

export default defineConfig({
  plugins: [react(), spdx()],
  define: { 'process.env.NODE_ENV': JSON.stringify('production') },
  build: {
    outDir: '../ui/react',
    emptyOutDir: true,
    sourcemap: false,
    lib: {
      entry: 'src/main.tsx',
      name: 'ngcdbReact',
      formats: ['iife'],
      fileName: () => 'ngcdb-react.js',
    },
  },
});
