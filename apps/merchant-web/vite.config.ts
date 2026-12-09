import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Vitest and Vite share one config: the component tests mount the components
// the build ships.
//
// The merchant console talks to three route families, and they live on two
// services in development: products and shop membership on the edge (18091),
// orders, shipping, after-sale and review replies on Trade (18092). The more
// specific keys are listed above `/api` because a more specific key wins.
export default defineConfig({
  plugins: [vue()],
  server: {
    proxy: {
      '/api/shops': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      '/api/me/shops': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
      '/api/reviews': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      '/api/after-sales': {
        target: 'http://127.0.0.1:18092',
        changeOrigin: true,
      },
      '/api': {
        target: 'http://127.0.0.1:18091',
        changeOrigin: true,
      },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts'],
    restoreMocks: true,
  },
})
