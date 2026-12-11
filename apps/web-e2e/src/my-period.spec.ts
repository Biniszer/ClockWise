import { expect, test } from '@playwright/test';

import { signIn } from './session';

test('screen 3: my period calendar, summary and a day opening screen 2', async ({ page }) => {
  await signIn(page, '/period');
  await expect(page.getByRole('heading', { name: 'Mój okres' })).toBeVisible();
  await expect(page.locator('[data-test=range]')).toHaveText(/\d{4}-\d{2}-\d{2} – \d{4}-\d{2}-\d{2}/);
  await expect(page.locator('[data-test=summary]')).toBeVisible();

  const day = page.locator('[data-test=calendar] button.day:not([disabled])').first();
  const date = await day.locator('.date').innerText();
  await day.click();
  await expect(page).toHaveURL(new RegExp(`[?&]day=\\d{4}-\\d{2}-${date}`));
  await expect(page.getByRole('heading', { name: 'Mój dzień' })).toBeVisible();
});
