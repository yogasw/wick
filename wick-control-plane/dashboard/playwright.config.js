import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './e2e',
  use: { baseURL: 'http://127.0.0.1:4173', launchOptions: { executablePath: process.env.CHROMIUM_PATH || undefined } },
  webServer: [
    {
      command: 'npm run dev -- --port 4173 --strictPort',
      url: 'http://127.0.0.1:4173',
      env: { VITE_MANAGEMENT_MODE: 'demo' },
      reuseExistingServer: false,
    },
    {
      command: 'npm run dev -- --port 4175 --strictPort',
      url: 'http://127.0.0.1:4175',
      env: { VITE_MANAGEMENT_MODE: 'owner-readonly' },
      reuseExistingServer: false,
    },
    {
      command: 'npm run dev -- --port 4176 --strictPort',
      url: 'http://127.0.0.1:4176',
      env: { VITE_MANAGEMENT_MODE: 'owner-management' },
      reuseExistingServer: false,
    },
  ],
});
