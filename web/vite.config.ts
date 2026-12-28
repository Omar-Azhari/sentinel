/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The dev server proxies /api to the Go API so cookies stay same-origin.
const api = process.env.SENTINEL_API_URL ?? 'http://127.0.0.1:8180'

export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    // Playwright writes reports next to the app; reloading on those would
    // interrupt the end-to-end run.
    watch: { ignored: ['**/playwright-report/**', '**/test-results/**', '**/e2e/**'] },
    proxy: {
      '/api': { target: api, changeOrigin: false },
    },
  },
  preview: { host: '127.0.0.1', port: 4173 },
  build: { sourcemap: true, target: 'es2022' },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
  },
})
