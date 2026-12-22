import { workspaceRoot } from '@nx/devkit';
import { nxE2EPreset } from '@nx/playwright/preset';
import { defineConfig, devices } from '@playwright/test';
import { join } from 'node:path';

const baseURL = process.env['BASE_URL'] ?? 'http://localhost:4200';
export const storageState = join(workspaceRoot, 'dist/.playwright/apps/web-e2e/session.json');
export const sessionOf = (login: string) => join(workspaceRoot, `dist/.playwright/apps/web-e2e/session-${login}.json`);
export { baseURL };

export default defineConfig({
  ...nxE2EPreset(__filename, { testDir: './src' }),
  use: {
    baseURL,
    ignoreHTTPSErrors: baseURL.startsWith('https://'),
    locale: 'pl-PL',
    timezoneId: 'Europe/Warsaw',
    trace: 'on-first-retry',
  },
  webServer: process.env['BASE_URL']
    ? undefined
    : {
        command: 'pnpm nx run web:serve',
        url: baseURL,
        reuseExistingServer: true,
        cwd: workspaceRoot,
        timeout: 180_000,
      },
  projects: [
    { name: 'login', testMatch: /login\.setup\.ts/ },
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], storageState },
      dependencies: ['login'],
    },
  ],
});
