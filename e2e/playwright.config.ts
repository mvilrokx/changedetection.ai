import { defineConfig, devices } from '@playwright/test';

// make e2e starts the stack, then runs this from the host. The app answers only to its own Host, localhost:9999.
export default defineConfig({
  testDir: '.',
  testMatch: '*.spec.ts',
  timeout: 3 * 60_000,
  workers: 1,
  reporter: 'list',
  outputDir: 'test-results',
  use: {
    baseURL: 'http://localhost:9999',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
});
