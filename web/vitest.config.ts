// SPDX-License-Identifier: AGPL-3.0-only

// Component and helper tests (`npm test`). Separate from vite.config.ts so
// tests run with React's development build in jsdom; the bundle only
// follows imports from src/main.tsx, so *.test.* files never reach it.
import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
    setupFiles: ['src/test-setup.ts'],
  },
});
