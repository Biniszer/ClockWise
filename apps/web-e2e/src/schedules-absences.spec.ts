import { expect, Locator, Page, test } from '@playwright/test';

import { pageAs, signIn, web2, web3 } from './session';

const button = (page: Page | Locator, test: string) => page.locator(`[data-test=${test}] button`);

function nextMonth(): string {
  const d = new Date();
  d.setUTCDate(1);
  d.setUTCMonth(d.getUTCMonth() + 1);
  return d.toISOString().slice(0, 7);
}

function mondayOfWeek(n: number): string {
  const d = new Date(`${nextMonth()}-01T00:00:00Z`);
  d.setUTCDate(d.getUTCDate() + ((8 - d.getUTCDay()) % 7) + 7 * n);
  return d.toISOString().slice(0, 10);
}

const plus = (day: string, n: number) => {
  const d = new Date(`${day}T00:00:00Z`);
  d.setUTCDate(d.getUTCDate() + n);
  return d.toISOString().slice(0, 10);
};

test.describe.configure({ mode: 'serial', timeout: 90_000 });

test('screens 10, 5, 9: a published shift given away, accepted by the colleague and approved by the manager', async ({
  page,
  browser,
}) => {
  const day = mondayOfWeek(1);
  await signIn(page, '/department-schedule');
  await page.locator('[data-test=department]').selectOption({ label: 'E2E' });
  await page.locator('[data-test=month]').fill(day.slice(0, 7));
  await page.locator('[data-test=filter]').fill('Web2');
  const cell = page.locator(`td[data-cell$="|${day}"]`).first();
  await cell.click();
  await page.locator('[data-test=shifts]').fill('08:00-16:00/15');
  await button(page, 'set').click();
  await expect(cell).toContainText('08:00-16:00');
  await page.locator('[data-test=filter]').fill('Web3');
  const free = page.locator(`td[data-cell$="|${day}"]`).first();
  await free.click();
  await page.locator('[data-test=day-type]').selectOption('day_off');
  await button(page, 'set').click();
  await expect(free).toContainText('wolne');
  await button(page, 'publish').click();
  const anyway = button(page, 'publish-anyway');
  await expect(page.locator('[data-test=published]').or(anyway)).toBeVisible();
  if (await anyway.isVisible()) {
    await anyway.click();
  }
  await expect(page.locator('[data-test=published]')).toBeVisible();

  const employee = await pageAs(browser, web2, '/schedule');
  await button(employee, 'next').click();
  await employee.locator(`[data-date="${day}"]`).click();
  await expect(employee.locator('[data-test=published]')).toBeVisible();
  await employee.locator('[data-test=swap-kind]').selectOption('give');
  await employee.locator('[data-test=swap-partner]').selectOption({ label: 'Web3 E2E' });
  await button(employee, 'swap-submit').click();
  await expect(employee.locator('[data-test=swap-requested]').first()).toBeVisible();

  const colleague = await pageAs(browser, web3, '/schedule');
  await button(colleague, 'next').click();
  await button(colleague, 'accept').first().click();
  await expect(colleague.locator('[data-test=swap-accepted]').first()).toBeVisible();

  await page.goto('/decisions?kind=swap');
  const swap = page.locator('[data-test=item-swap]').filter({ hasText: 'Web2' }).first();
  await swap.locator('[data-test=details] button').click();
  await expect(button(page, 'reject')).toBeDisabled();
  await button(page, 'approve').click();
  await expect(page.locator('[data-test=detail]')).toHaveCount(0);

  await colleague.reload();
  await button(colleague, 'next').click();
  await expect(colleague.locator(`[data-date="${day}"]`)).toContainText('08:00–16:00');
});

test('screens 6, 9: on-demand over 4 days is blocked, a leave request is approved, then cancellation asked; own request has no action', async ({
  page,
  browser,
}) => {
  const monday = mondayOfWeek(2 + (Math.floor(Date.now() / 60_000) % 40));
  const employee = await pageAs(browser, web2, '/absences');
  const form = employee.locator('[data-test=request]');
  await form.locator('[data-test=type]').selectOption({ label: 'Urlop na żądanie' });
  await form.locator('[data-test=from]').fill(monday);
  await form.locator('[data-test=to]').fill(plus(monday, 11));
  await button(employee, 'check').click();
  await expect(employee.locator('[data-test=block]').first()).toBeVisible();
  await expect(button(employee, 'send')).toBeDisabled();

  const leave = plus(monday, 7);
  await form.locator('[data-test=type]').selectOption({ label: 'Urlop wypoczynkowy' });
  await form.locator('[data-test=from]').fill(leave);
  await form.locator('[data-test=to]').fill(leave);
  await button(employee, 'check').click();
  await expect(employee.locator('[data-test=warning]').first()).toBeVisible();
  await button(employee, 'send').click();
  await expect(employee.locator('[data-test=absence-submitted]').first()).toBeVisible();

  await signIn(page, '/absences');
  const own = page.locator('[data-test=request]');
  await own.locator('[data-test=type]').selectOption({ label: 'Urlop wypoczynkowy' });
  await own.locator('[data-test=from]').fill(leave);
  await own.locator('[data-test=to]').fill(leave);
  await button(page, 'send').click();
  await expect(page.locator('[data-test=absence-submitted]').first()).toBeVisible();

  await page.goto('/');
  await page.locator('[data-test=add-punch] button').click();
  const dialog = page.getByRole('dialog');
  await dialog.locator('input[name=time]').fill('16:05');
  await dialog.locator('textarea[name=reason]').fill(`own ${leave}`);
  await dialog.getByRole('button', { name: 'Złóż wniosek' }).click();
  await expect(page.locator('[data-test=filed]')).toBeVisible();
  await page.goto('/decisions?kind=correction');
  const mine = page
    .locator('[data-test=item-correction]')
    .filter({ hasText: `own ${leave}` })
    .first();
  await mine.locator('[data-test=details] button').click();
  await expect(page.locator('[data-test=own]')).toBeVisible();
  await expect(button(page, 'approve')).toHaveCount(0);

  await page.goto('/decisions?kind=absence');
  await expect(page.locator('[data-test=items]')).toBeVisible();
  await expect(page.locator('[data-test=item-absence]').filter({ hasText: 'Web E2E' })).toHaveCount(0);
  const theirs = page.locator('[data-test=item-absence]').filter({ hasText: 'Web2' }).first();
  await theirs.locator('[data-test=details] button').click();
  await expect(button(page, 'reject')).toBeDisabled();
  await button(page, 'approve').click();
  await expect(page.locator('[data-test=detail]')).toHaveCount(0);

  await employee.reload();
  if (leave.slice(0, 4) > String(new Date().getFullYear())) {
    await employee.locator('[data-test=next-year]').click();
  }
  const approved = employee.locator('[data-test=absence-approved]').first();
  await approved.locator('[data-test=ask-cancel] button').click();
  await expect(employee.locator('[data-test=absences]')).toContainText('prośba o anulowanie');

  await page.goto('/decisions?kind=cancellation');
  const cancellation = page.locator('[data-test=item-cancellation]').filter({ hasText: 'Web2' }).first();
  await cancellation.locator('[data-test=details] button').click();
  await button(page, 'approve').click();
  await expect(page.locator('[data-test=detail]')).toHaveCount(0);

  await page.goto('/absences');
  if (leave.slice(0, 4) > String(new Date().getFullYear())) {
    await page.locator('[data-test=next-year]').click();
  }
  const pending = page.locator('[data-test=withdraw] button');
  await expect(pending.first()).toBeVisible();
  for (let left = await pending.count(); left > 0; left--) {
    await pending.first().click();
    await expect(pending).toHaveCount(left - 1);
  }
});
