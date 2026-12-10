import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'
import { rollupInput } from './build-entries'

// The shared HTTP layer is consumed as source: the workspace package ships
// TypeScript, and Vite compiles it with the app so a change to it is part of
// the app's build and its tests, not a pre-built artifact. The theme stylesheet
// gets its own alias: Vite's string aliases match on prefix, so `@my-market/web`
// alone would resolve `@my-market/web/theme.css` to `.../index.ts/theme.css`.
const sharedWeb = resolve(__dirname, '../../packages/web/src/index.ts')
const sharedTheme = resolve(__dirname, '../../packages/web/src/theme.css')

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: { '@my-market/web/theme.css': sharedTheme, '@my-market/web': sharedWeb },
  },
  server: {
    // The page and the API are one origin in production. In development they
    // are three processes, so the dev server forwards /api to the Java edge
    // (merchant onboarding and products) and /v1 to the Go query API (approved
    // analytics metrics, served at /v1/metrics/{name}); the client's default
    // (same origin) then works unchanged in both.
    //
    // The review and fulfilment queues are Trade's, not the edge's: they read
    // Trade's own tables, so those paths are forwarded to 18092 first. A more
    // specific key wins over `/api`, which is why they are listed above it.
    proxy: {
      '/api/reviews': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      '/api/fulfillment': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      '/api/seckill': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      // After-sale requests are Trade's own rows; the arbitration queue and the
      // refund execution both read and write them there, not at the edge.
      '/api/after-sales': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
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
  build: {
    rollupOptions: {
      // The production entry, plus the browser-acceptance page only when the
      // build asks for it (see harnessEnabled).
      input: rollupInput(__dirname, process.env),
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts', 'test/**/*.spec.ts'],
    // The tests assert on rendered text and request payloads; there is no
    // browser and no real network, so a failure is always a behaviour change.
    restoreMocks: true,
  },
})
