import { expect, test as setup } from '@playwright/test';

import { storageState } from '../playwright.config';
import { signIn, totp } from './session';

setup('totp matches RFC 6238', () => {
  expect(totp('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ', 59_000)).toBe('287082');
});

setup('sign in through the Zitadel form', async ({ page }) => {
  await signIn(page);
  await expect(page.getByRole('heading', { name: 'Mój dzień' })).toBeVisible();
  await page.context().storageState({ path: storageState });
});
