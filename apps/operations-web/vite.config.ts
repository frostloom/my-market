import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

// Same shape as customer-web: one config for the build and the tests, so the
// components under test are the components that ship.
export default defineConfig({
  plugins: [vue()],
  server: {
    // The page and the API are one origin in production. In development they
    // are two processes, so the dev server forwards /api to the Java edge (merchant onboarding and products);
    // the client's default (same origin) then works unchanged in both.
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
    },
  },
  build: {
    rollupOptions: {
      // The browser-acceptance page is a second entry, so the harness ships in
      // the build and mounts the same modules the app does.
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
