import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './tests',
  testMatch: '**/*.pw.ts',
  testIgnore: '**/*.production.pw.ts',
  fullyParallel: true,
  // A worker runs a browser with its own content processes, alongside Vite.
  // Four workers exhaust the test budget on the four-core hosted runner.
  workers: 2,
  use: { baseURL: 'http://127.0.0.1:5174', trace: 'retain-on-failure' },
  projects: [
    { name: 'chromium', use: { ...devices['Desktop Chrome'] } },
    {
      name: 'firefox',
      testMatch: '**/*.critical.pw.ts',
      use: { ...devices['Desktop Firefox'] },
    },
    {
      name: 'webkit',
      testMatch: '**/*.critical.pw.ts',
      use: { ...devices['Desktop Safari'] },
    },
    {
      name: 'mobile-webkit',
      testMatch: '**/*.critical.pw.ts',
      use: { ...devices['iPhone 13'], browserName: 'webkit' },
    },
  ],
  webServer: {
    command:
      'npm run dev -- --mode browser-test --host 127.0.0.1 --port 5174 --strictPort',
    url: 'http://127.0.0.1:5174',
    reuseExistingServer: false,
  },
})
