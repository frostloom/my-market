import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

const edge = 'http://127.0.0.1:18091'
const trade = 'http://127.0.0.1:18092'

export default defineConfig({
  plugins: [vue()],
  publicDir: resolve(__dirname, '../../docs/design-v2/assets'),
  server: {
    port: 5173,
    fs: { allow: [resolve(__dirname, '../..')] },
    proxy: {
      '/api/conversations': { target: edge, changeOrigin: true },
      '/api/reports': { target: edge, changeOrigin: true },
      '/api/content': { target: edge, changeOrigin: true },
      '/api/shops': { target: trade, changeOrigin: true },
      '/api/catalog': { target: trade, changeOrigin: true },
      '/api/cart': { target: trade, changeOrigin: true },
      '/api/checkout': { target: trade, changeOrigin: true },
      '/api/orders': { target: trade, changeOrigin: true },
      '/api/payments': { target: trade, changeOrigin: true },
      '^/api/me/(context|profile|addresses|favorites)': { target: edge, changeOrigin: true },
      '/api/me': { target: trade, changeOrigin: true },
      '/api/after-sales': { target: trade, changeOrigin: true },
      '/api/reviews': { target: trade, changeOrigin: true },
      '/api/ai': { target: 'http://127.0.0.1:18080', changeOrigin: true },
      '/api/events': { target: 'http://127.0.0.1:18080', changeOrigin: true },
      '/api/seckill': { target: 'http://127.0.0.1:18090', changeOrigin: true },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts', 'test/**/*.spec.ts'],
    restoreMocks: true,
  },
})
