import { expect, test as setup } from '@playwright/test';

import { baseURL, sessionOf, storageState } from '../playwright.config';
import { signIn, totp, web2, web3 } from './session';

setup('totp matches RFC 6238', () => {
  expect(totp('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ', 59_000)).toBe('287082');
});

setup('sign in through the Zitadel form', async ({ page }) => {
  await signIn(page);
  await expect(page.getByRole('heading', { name: 'Mój dzień' })).toBeVisible();
  await page.context().storageState({ path: storageState });
});

for (const user of [web2, web3]) {
  setup(`sign in as ${user.login}`, async ({ browser }) => {
    const context = await browser.newContext({
      baseURL,
      ignoreHTTPSErrors: baseURL.startsWith('https://'),
      locale: 'pl-PL',
      timezoneId: 'Europe/Warsaw',
    });
    const page = await context.newPage();
    await signIn(page, '/', user);
    await expect(page.getByRole('heading', { name: 'Mój dzień' })).toBeVisible();
    await context.storageState({ path: sessionOf(user.login) });
    await context.close();
  });
}
