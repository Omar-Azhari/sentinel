import { defineConfig, devices } from '@playwright/test'

// End-to-end tests run against a real stack: either `docker compose up`
// (E2E_BASE_URL=http://localhost:8080, as in CI) or the local dev setup
// (Vite on 5273 proxying to the Go API). They change demo state (target
// modes, incidents, status updates), so they run serially in one worker.
export default defineConfig({
  testDir: './e2e',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 4 * 60_000,
  expect: { timeout: 15_000 },
  reporter: [['list'], ['html', { open: 'never' }]],
  use: {
    baseURL: process.env.E2E_BASE_URL ?? 'http://localhost:5273',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    timezoneId: 'Australia/Sydney',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } }],
})
