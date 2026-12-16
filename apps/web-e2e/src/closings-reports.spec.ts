import { expect, Page, test } from '@playwright/test';

import { signIn } from './session';

const button = (page: Page, test: string) => page.locator(`[data-test=${test}] button`);
const today = new Date().toISOString().slice(0, 10);

test('screen 17: closing a department shows progress, then closed and refused with reasons', async ({ page }) => {
  await signIn(page, '/closings');
  await page.locator('[data-test=day]').fill(today);
  await page.locator('[data-test=day]').blur();
  await page.locator('[data-test=tree] tbody button').first().click();
  await expect(page.locator('[data-test=employments] tbody tr').first()).toBeVisible();
  await button(page, 'close-department').click();
  await expect(page.locator('[data-test=job-done]')).toBeVisible({ timeout: 30_000 });
  await expect(page.locator('[data-test=rejected]')).toContainText('okres się nie skończył');
});

test('screen 18: a template built from blocks previews, a report runs live and downloads; export waits for closings', async ({
  page,
}) => {
  const n = String(Date.now() % 100_000_000);
  await signIn(page, '/reports');
  await page.locator('[data-test=tab-templates]').click();
  await page.locator('[data-test=template-name]').fill(`Szablon ${n}`);
  await page.locator('[data-test=column-0] [data-test=column-label]').fill('Przepracowane');
  await button(page, 'add-column').click();
  const calc = page.locator('[data-test=column-1]');
  await calc.locator('[data-test=column-label]').fill('W godzinach');
  await calc.locator('[data-test=column-kind]').selectOption('expression');
  await calc.locator('[data-test=add-measure-select]').selectOption('worked');
  await calc.locator('[data-test=add-measure] button').click();
  await calc.locator('[data-test="op-/"] button').click();
  await calc.locator('[data-test=number]').fill('60');
  await calc.locator('[data-test=add-number] button').click();
  await expect(calc.locator('[data-test=expression-text]')).toHaveText('worked / 60');

  await page.locator('[data-test=preview-search]').fill('Web');
  await page.locator('[data-test=preview-person]').first().check();
  await button(page, 'preview').click();
  await expect(page.locator('[data-test=preview-rows] thead')).toContainText('W godzinach', { timeout: 30_000 });
  await button(page, 'save-template').click();
  await expect(page.locator('[data-test=error]')).toHaveCount(0);

  await page.locator('[data-test=tab-orders]').click();
  await page.locator('[data-test=order-template]').selectOption({ label: `Szablon ${n}` });
  await page.locator('[data-test=order-from]').fill(`${today.slice(0, 7)}-01`);
  await page.locator('[data-test=order-to]').fill(today);
  await button(page, 'order-submit').click();
  const ready = page.locator('[data-test=report-done]').filter({ hasText: `Szablon ${n}` });
  await expect(ready).toBeVisible({ timeout: 60_000 });
  await ready.locator('[data-test=show] button').click();
  await expect(page.locator('[data-test=rows] thead')).toContainText('W godzinach');
  const file = page.waitForEvent('download');
  await ready.locator('[data-test=file-csv] button').click();
  expect((await file).suggestedFilename()).toBe(`Szablon ${n}.csv`);

  await page.locator('[data-test=tab-exports]').click();
  await page.locator('[data-test=export-name]').fill(`Płace ${n}`);
  await button(page, 'save-export-template').click();
  await page.locator('[data-test=run-template]').selectOption({ label: `Płace ${n}` });
  await page.locator('[data-test=run-day]').fill(today);
  await button(page, 'run-submit').click();
  await expect(page.locator('[data-test=blocked]')).toBeVisible();
  await page.locator('[data-test=blocked] a').click();
  await expect(page).toHaveURL(/\/closings$/);
});
