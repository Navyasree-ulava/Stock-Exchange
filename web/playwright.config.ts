import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: 'tests',
  globalSetup: './tests/build.ts',
  fullyParallel: true,
  workers: process.env.CI ? 2 : 3,
  timeout: 40_000,
  expect: { timeout: 8_000 },
  forbidOnly: !!process.env.CI,
  reporter: 'list',
  use: {
    ...devices['Desktop Chrome'],
    viewport: { width: 1360, height: 900 },
    // Uses the Chrome that is already installed. CI downloads its own.
    channel: process.env.CI ? undefined : 'chrome',
    trace: 'retain-on-failure',
  },
})
