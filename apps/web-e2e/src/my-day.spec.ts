import { expect, test } from '@playwright/test';

import { signIn } from './session';

test('screen 2: my day with status, punches and a missing punch request', async ({ page }) => {
  await signIn(page);
  await expect(page.getByRole('heading', { name: 'Mój dzień' })).toBeVisible();
  await expect(page.locator('[data-test=status]')).not.toBeEmpty();
  await expect(page.locator('[data-test=punches]')).toBeAttached();

  await page.locator('[data-test=add-punch] button').click();
  const dialog = page.getByRole('dialog');
  await dialog.locator('input[name=time]').fill('07:55');
  await dialog.locator('textarea[name=reason]').fill(`e2e my day ${Date.now()}`);
  await dialog.getByRole('button', { name: 'Złóż wniosek' }).click();
  await expect(page.locator('[data-test=filed]')).toBeVisible();
});
