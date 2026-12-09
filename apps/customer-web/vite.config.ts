import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Vitest and Vite share one config: the component tests mount the same
// components the build ships, so a green test is evidence about the app and
// not about a second, test-only copy of it.
export default defineConfig({
  plugins: [vue()],
  server: {
    // The page and the API are one origin in production. In development they
    // are three processes, so the dev server forwards /api to the Java trade
    // service (cart, checkout, orders, payment, after-sale, reviews, coupons)
    // and the conversation and report paths to the edge, which owns their
    // tables. A more specific key wins over `/api`, so the edge paths are
    // listed first. The client's default (same origin) then works unchanged.
    proxy: {
      '/api/conversations': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
      '/api/reports': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
      '/api': {
        target: 'http://127.0.0.1:18092',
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
