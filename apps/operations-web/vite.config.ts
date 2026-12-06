import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Same shape as customer-web: one config for the build and the tests, so the
// components under test are the components that ship.
export default defineConfig({
  plugins: [vue()],
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts'],
    // The tests assert on rendered text and request payloads; there is no
    // browser and no real network, so a failure is always a behaviour change.
    restoreMocks: true,
  },
})
