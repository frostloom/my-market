import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

// The shared package ships components (the login gate) as well as plain
// modules, so its tests need the Vue plugin and a DOM. The HTTP and OIDC tests
// run in the same environment; none of them touch the network.
export default defineConfig({
  plugins: [vue()],
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts'],
    restoreMocks: true,
  },
})
