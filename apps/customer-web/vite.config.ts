import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

// Vitest and Vite share one config: the component tests mount the same
// components the build ships, so a green test is evidence about the app and
// not about a second, test-only copy of it.
export default defineConfig({
  plugins: [vue()],
  server: {
    // The page and the API are one origin in production. In development they
    // are two processes, so the dev server forwards /api to the Java trade service (cart, checkout, orders, payment, after-sale);
    // the client's default (same origin) then works unchanged in both.
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
    },
  },
  build: {
    rollupOptions: {
      // The browser-acceptance page is a second entry: it mounts the same
      // modules against a real API, so the harness ships in the build rather
      // than existing only in a test directory.
      input: {
        main: resolve(__dirname, 'index.html'),
        harness: resolve(__dirname, 'browser-harness.html'),
      },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts'],
    // The tests assert on rendered text and request payloads; there is no
    // browser and no real network, so a failure is always a behaviour change.
    restoreMocks: true,
  },
})
