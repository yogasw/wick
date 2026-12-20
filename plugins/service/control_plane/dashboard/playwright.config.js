import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './e2e',
  use: { baseURL: 'http://127.0.0.1:4173', launchOptions: { executablePath: process.env.CHROMIUM_PATH || undefined } },
  webServer: {
    command: 'npm run dev -- --port 4173 --strictPort',
    url: 'http://127.0.0.1:4173',
    env: {
      VITE_R2_TEST_SNAPSHOT_VERIFIED: 'true',
      VITE_R2_ACCOUNT_ID: 'a'.repeat(32),
      VITE_R2_STAGING_BUCKET: 'fixture-stage',
      VITE_R2_IMMUTABLE_BUCKET: 'fixture-final',
    },
    reuseExistingServer: false,
  },
});
