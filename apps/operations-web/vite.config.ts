import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

const edge = process.env.VITE_EDGE_URL || 'http://127.0.0.1:18091'
const trade = process.env.VITE_TRADE_URL || 'http://127.0.0.1:18092'
const gateway = process.env.VITE_GATEWAY_URL || 'http://127.0.0.1:18080'

export default defineConfig({
  plugins: [vue()],
  publicDir: resolve(__dirname, '../../docs/design-v2/assets'),
  server: {
    port: 5174,
    fs: { allow: [resolve(__dirname, '../..')] },
    proxy: {
      '/api/conversations': { target: edge, changeOrigin: true },
      '/api/reports': { target: edge, changeOrigin: true },
      '/api/content': { target: edge, changeOrigin: true },
      '/api/merchants': { target: edge, changeOrigin: true },
      '^/api/me/(context|profile|addresses|favorites|shops)': { target: edge, changeOrigin: true },
      // Shop-scoped trade resources share the /api/shops prefix with Edge
      // membership routes; list them before the broader Edge context.
      '^/api/shops/[^/]+/(orders|after-sales|reviews|inventory|overview)': { target: trade, changeOrigin: true },
      '/api/shops': { target: edge, changeOrigin: true },
      '/api/products': { target: edge, changeOrigin: true },
      '/api/reviews': { target: trade, changeOrigin: true },
      '/api/coupons': { target: trade, changeOrigin: true },
      '/api/after-sales': { target: trade, changeOrigin: true },
      '/api/fulfillment': { target: trade, changeOrigin: true },
      '/api/seckill': { target: trade, changeOrigin: true },
      '/api/orders': { target: trade, changeOrigin: true },
      '/api/ai': { target: gateway, changeOrigin: true },
      '/api/analytics': { target: gateway, changeOrigin: true },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts', 'test/**/*.spec.ts'],
    restoreMocks: true,
  },
})
