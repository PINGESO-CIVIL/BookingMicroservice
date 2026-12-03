import { defineConfig, devices } from '@playwright/test'
const composeUrl = process.env.BOOKING_PLAYWRIGHT_URL
const baseURL = composeUrl ?? 'http://127.0.0.1:5180'

export default defineConfig({
  testDir: './tests/e2e',
  outputDir: '../../reports/playwright',
  fullyParallel: true,
  workers: 2,
  use: {
    baseURL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [
    {
      name: 'desktop',
      use: {
        ...devices['Desktop Chrome'],
        channel: process.env.PLAYWRIGHT_CHANNEL,
        viewport: { width: 1440, height: 1000 },
      },
    },
  ],
  webServer: composeUrl
    ? undefined
    : {
        command: 'pnpm dev --port 5180',
        env: { VITE_MOCK_API: 'false' },
        url: baseURL,
        reuseExistingServer: !process.env.CI,
      },
  reporter: [['list']],
})
