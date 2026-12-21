import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

const edge = process.env.VITE_EDGE_URL || 'http://127.0.0.1:18091'
const trade = process.env.VITE_TRADE_URL || 'http://127.0.0.1:18092'
const gateway = process.env.VITE_GATEWAY_URL || 'http://127.0.0.1:18080'
const bff = process.env.VITE_BFF_URL || 'http://127.0.0.1:18090'

export default defineConfig({
  plugins: [vue()],
  publicDir: resolve(__dirname, '../../docs/design-v2/assets'),
  server: {
    port: 5173,
    fs: { allow: [resolve(__dirname, '../..')] },
    proxy: {
      '/api/conversations': { target: edge, changeOrigin: true },
      '/api/messaging': { target: edge, changeOrigin: true, ws: true },
      '/api/media': { target: edge, changeOrigin: true },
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
      '/api/ai': { target: gateway, changeOrigin: true },
      '/api/events': { target: gateway, changeOrigin: true },
      '/api/seckill': {
        target: bff,
        changeOrigin: true,
        rewrite: (path) => path.replace(/^\/api\/seckill/, '/api/v1/seckill'),
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: [resolve(__dirname, 'test/setup.ts')],
    include: ['src/**/*.spec.ts', 'test/**/*.spec.ts'],
    restoreMocks: true,
  },
})
