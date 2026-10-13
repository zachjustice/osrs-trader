import { defineConfig, devices } from '@playwright/test'

const baseURL = process.env.FLIP_QA_BASE_URL
if (!baseURL)
  throw new Error('FLIP_QA_BASE_URL must name the e2e/tools/qa deployment')

export default defineConfig({
  testDir: './tests',
  testMatch: '**/*.production.pw.ts',
  workers: 1,
  use: {
    baseURL,
    ignoreHTTPSErrors: true,
    trace: 'retain-on-failure',
  },
  projects: [
    {
      name: 'phone-390',
      use: { ...devices['iPhone 13'], browserName: 'chromium' },
    },
    {
      name: 'tablet-768',
      use: {
        ...devices['Desktop Chrome'],
        viewport: { width: 768, height: 1024 },
      },
    },
    {
      name: 'desktop-1440',
      use: {
        ...devices['Desktop Chrome'],
        viewport: { width: 1440, height: 900 },
      },
    },
  ],
})
