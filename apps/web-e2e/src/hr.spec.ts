import { expect, Page, test } from '@playwright/test';
import { generateKeyPairSync } from 'node:crypto';

import { confirmOperation, signIn } from './session';

const suffix = () => String(Date.now() % 100_000_000);
const year = new Date().getFullYear();
const today = new Date().toISOString().slice(0, 10);
const button = (page: Page, test: string) => page.locator(`[data-test=${test}] button`);

function csv(name: string, content: string) {
  return { name, mimeType: 'text/csv', buffer: Buffer.from(content) };
}

async function addPerson(page: Page, lastName: string): Promise<string> {
  await page.goto('/people');
  await page.locator('input[name=firstName]').fill('Jan');
  await page.locator('input[name=lastName]').fill(lastName);
  await button(page, 'add').click();
  await page.waitForURL(/\/people\/[0-9a-f-]{36}$/);
  return page.url().split('/').pop() ?? '';
}

test('screen 12: a file with an error is blocked, the fixed one saves; account invited, code, blocked', async ({
  page,
}) => {
  test.setTimeout(240_000);
  const n = suffix();
  const header = 'employeeNumber,firstName,lastName,login,email,department,from,to,fte';
  const file = (fte: string) => csv('people.csv', `${header}\nI${n},Anna,Import${n},,,E2E,${today},,${fte}\n`);
  await signIn(page, '/people/import');
  await page.locator('[data-test=persons-file]').setInputFiles(file('abc'));
  await button(page, 'persons-check').click();
  await expect(page.locator('cw-import-preview')).toBeVisible();
  await expect(button(page, 'persons-save')).toBeDisabled();
  await page.locator('[data-test=persons-file]').setInputFiles(file('1/1'));
  await button(page, 'persons-check').click();
  await button(page, 'persons-save').click();
  await expect(page.locator('[data-test=persons-result]')).toBeVisible();

  await page.goto('/people');
  await page.locator('[data-test=search]').fill(`Import${n}`);
  await page.getByRole('link', { name: `Import${n} Anna` }).click();
  await expect(page.locator('[data-test=account]')).toBeVisible();
  const login = page.locator('div.actions input').first();
  await login.fill(`imp${n}`);
  await expect(login).toHaveValue(`imp${n}`);
  const requested = page.waitForResponse((r) => r.url().endsWith('/account') && r.request().method() === 'POST');
  await button(page, 'request').click();
  expect((await requested).status()).toBe(202);
  await confirmOperation(page);
  await button(page, 'confirm-back').click();
  await page.waitForURL(/\/people\/[0-9a-f-]{36}$/);
  await expect(async () => {
    await page.reload();
    await expect(button(page, 'code')).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 60_000 });
  await button(page, 'code').click();
  await confirmOperation(page);
  await expect(page.locator('[data-test=confirm-qr]')).toBeVisible();
  await button(page, 'confirm-back').click();
  await page.waitForURL(/\/people\/[0-9a-f-]{36}$/);
  await button(page, 'block').click();
  await expect(button(page, 'unblock')).toBeVisible();
  await expect(button(page, 'code')).toHaveCount(0);

  await page.goto('/access');
  await expect(page.locator('[data-test=access-requests]')).toContainText(`imp${n}`);
});

test('screen 13: new policy, Labour Code error at the field, past version after the impact, new department', async ({
  page,
}) => {
  const n = suffix();
  await signIn(page, '/departments');
  await page.locator('[data-test=policy-name]').fill(`Polityka ${n}`);
  await page.locator('[data-test=valid-from]').fill(`${year}-01-01`);
  await button(page, 'save-version').click();
  await expect(page.locator('[data-test=versions]')).toContainText(`${year}-01-01`);

  await page.locator('[data-test=field-paidBreak]').fill('5');
  await page.locator('[data-test=field-paidBreak]').blur();
  await page.locator('[data-test=valid-from]').fill(`${year + 1}-01-01`);
  await button(page, 'save-version').click();
  await expect(page.locator('[data-test=error-paidBreak]')).toBeVisible();

  await page.locator('[data-test=field-paidBreak]').fill('30');
  await page.locator('[data-test=field-paidBreak]').blur();
  await page.locator('[data-test=valid-from]').fill(`${year}-06-01`);
  await button(page, 'save-version').click();
  await expect(page.locator('[data-test=version-impact]')).toBeVisible();
  await button(page, 'version-confirm').click();
  await expect(page.locator('[data-test=versions]')).toContainText(`${year}-06-01`);

  await page.locator('cw-department-tree button').first().click();
  const form = page.locator('[data-test=new-department]');
  await form.locator('input[name=name]').fill(`Dział ${n}`);
  await form.locator('[data-test=new-policy-select]').selectOption({ label: `Polityka ${n}` });
  await button(page, 'add-department').click();
  await expect(page.locator('[data-test=department] h2')).toHaveText(`Dział ${n}`);
  await expect(page.locator('[data-test=timeline]').first()).toContainText(`Polityka ${n}`);
});

test('screen 14: who has access shows the grant and how it applies', async ({ page }) => {
  await signIn(page, '/roles');
  await page.locator('[data-test=tab-access]').click();
  await page.locator('cw-department-tree button').first().click();
  await expect(page.locator('[data-test=access] tbody tr').first()).toBeVisible();
  await expect(page.locator('[data-test=access]')).toContainText('Administrator');
});

test('screen 15: printing three people skips the one without a badge; a silent device is flagged', async ({ page }) => {
  test.setTimeout(240_000);
  const n = suffix();
  await signIn(page);
  for (const i of [1, 2, 3]) {
    await addPerson(page, `Plak${n}x${i}`);
  }
  await page.goto('/badges');
  await page.locator('[data-test=search]').fill(`Plak${n}`);
  const rows = page.locator('[data-test=found] tr');
  await expect(rows).toHaveCount(3);
  for (const i of [0, 1]) {
    await rows.nth(i).locator('[data-test=show] button').click();
    await button(page, 'issue').click();
    await expect(page.locator('[data-test=person-badges]')).toContainText('plastic');
  }
  for (const i of [0, 1, 2]) {
    await rows.nth(i).locator('[data-test=choose]').check();
  }
  const download = page.waitForEvent('download');
  await button(page, 'print').click();
  expect((await download).suggestedFilename()).toBe('badges.pdf');
  await expect(page.locator('[data-test=notice]')).toContainText('1');

  await page.locator('[data-test=device-name]').fill(`Kiosk ${n}`);
  await button(page, 'add-device').click();
  await confirmOperation(page);
  await expect(page.locator('[data-test=confirm-qr]')).toBeVisible();
  const code = (await page.locator('[data-test=confirm-code]').textContent())?.trim() ?? '';
  const { publicKey } = generateKeyPairSync('rsa', {
    modulusLength: 2048,
    publicKeyEncoding: { type: 'spki', format: 'pem' },
    privateKeyEncoding: { type: 'pkcs8', format: 'pem' },
  });
  const paired = await page.request.post('/organization/v1/pairings', {
    data: { code, publicKey },
  });
  expect(paired.status()).toBe(201);
  await button(page, 'confirm-back').click();
  await page.waitForURL(/\/badges/);
  await expect(
    page.locator('[data-test=device-list] tr', { hasText: `Kiosk ${n}` }).locator('[data-test=silent]'),
  ).toBeVisible();
});

test('screen 16: a past holiday change shows the impact before saving', async ({ page }) => {
  const date = new Date(Date.now() - 86_400_000).toISOString().slice(0, 10);
  await signIn(page, '/holidays');
  const save = async () => {
    await button(page, 'save').click();
    await expect(page.locator('[data-test=impact]')).toBeVisible();
    await button(page, 'confirm').click();
    await expect(button(page, 'save')).toBeDisabled();
  };
  await page.locator(`[data-date="${date}"]`).click();
  const name = page.locator('[data-test=day] input[name=name]');
  const holiday = await name.inputValue();
  await name.fill(`Dzień e2e ${Date.now()}`);
  await page.locator('[data-test=day] button[type=submit]').click();
  await save();
  await page.locator(`[data-date="${date}"]`).click();
  if (holiday && !holiday.startsWith('Dzień e2e')) {
    await name.fill(holiday);
    await page.locator('[data-test=day] button[type=submit]').click();
  } else {
    await page.locator('[data-test=day]').getByRole('button', { name: 'Usuń' }).click();
  }
  await save();
});
