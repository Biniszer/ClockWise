import { expect, test } from '@playwright/test';

import { signIn } from './session';

test('screen 4: a request filed on screen 2 is listed and can be withdrawn', async ({ page }) => {
  const reason = `e2e withdraw ${Date.now()}`;
  await signIn(page);
  await page.locator('[data-test=add-punch] button').click();
  const dialog = page.getByRole('dialog');
  await dialog.locator('input[name=time]').fill('16:05');
  await dialog.locator('textarea[name=reason]').fill(reason);
  await dialog.getByRole('button', { name: 'Złóż wniosek' }).click();
  await expect(page.locator('[data-test=filed]')).toBeVisible();

  await page.goto('/requests');
  await expect(page.getByRole('heading', { name: 'Moje wnioski o korektę' })).toBeVisible();
  const request = page.locator('[data-test=request]').filter({ hasText: reason });
  await expect(request).toContainText('Złożony');
  await request.getByRole('button', { name: 'Wycofaj' }).click();
  await expect(request).toContainText('Wycofany');
  await expect(request.getByRole('button', { name: 'Wycofaj' })).toHaveCount(0);
});
