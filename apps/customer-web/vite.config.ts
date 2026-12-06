import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Vitest and Vite share one config: the component tests mount the same
// components the build ships, so a green test is evidence about the app and
// not about a second, test-only copy of it.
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
