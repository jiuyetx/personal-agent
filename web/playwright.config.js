import { defineConfig } from '@playwright/test'

const baseURL = 'http://127.0.0.1:4187'

export default defineConfig({
  testDir: 'e2e',
  use: { baseURL, channel: process.env.PLAYWRIGHT_CHANNEL || undefined },
  webServer: {
    command: 'npm run preview -- --host 127.0.0.1 --port 4187 --strictPort',
    url: baseURL,
    reuseExistingServer: false,
  },
})
