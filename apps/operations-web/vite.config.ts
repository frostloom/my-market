import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Same shape as customer-web: one config for the build and the tests, so the
// components under test are the components that ship.
export default defineConfig({
  plugins: [vue()],
  server: {
    // The page and the API are one origin in production. In development they
    // are two processes, so the dev server forwards /api to the Java edge
    // (merchant onboarding and products) and /v1 to the Go query API (approved
    // analytics metrics, served at /v1/metrics/{name}); the client's default
    // (same origin) then works unchanged in both.
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
      '/v1': {
        target: 'http://127.0.0.1:18120',
        changeOrigin: true,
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
