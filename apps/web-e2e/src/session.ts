import { workspaceRoot } from '@nx/devkit';
import { Browser, expect, Page } from '@playwright/test';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { createHmac } from 'node:crypto';

export interface WebUser {
  login: string;
  password: string;
  totpSecret: string;
}

export const web: WebUser = {
  login: process.env['E2E_WEB_LOGIN'] ?? 'e2e-web',
  password: process.env['E2E_WEB_PASSWORD'] ?? '',
  totpSecret: process.env['E2E_WEB_TOTP_SECRET'] ?? '',
};

export const web2: WebUser = {
  login: process.env['E2E_WEB2_LOGIN'] ?? 'e2e-web2',
  password: process.env['E2E_WEB2_PASSWORD'] ?? '',
  totpSecret: process.env['E2E_WEB2_TOTP_SECRET'] ?? '',
};

export const web3: WebUser = {
  login: process.env['E2E_WEB3_LOGIN'] ?? 'e2e-web3',
  password: process.env['E2E_WEB3_PASSWORD'] ?? '',
  totpSecret: process.env['E2E_WEB3_TOTP_SECRET'] ?? '',
};

export async function signIn(page: Page, path = '/', user = web): Promise<void> {
  await page.goto('/login');
  await page.getByRole('button', { name: 'Zaloguj' }).click();
  await zitadelForm(page, user);
  await page.waitForURL(inApp);
  if (path !== '/') {
    await page.goto(path);
  }
}

export async function zitadelForm(page: Page, user = web): Promise<void> {
  const zitadel = new URL(process.env['OIDC_ISSUER'] ?? 'http://localhost:8081').host;
  await page.waitForURL((url) => url.host === zitadel || inApp(url));
  if (new URL(page.url()).host !== zitadel) {
    return;
  }
  const submit = page.locator('#submit-button, [data-testid="submit-button"]');
  const password = page.locator('[name="password"]');
  const loginName = page.locator('[name="loginName"]');
  await password.or(loginName).first().waitFor();
  if (await loginName.isVisible()) {
    await loginName.fill(user.login);
    await submit.click();
  }
  await password.fill(required(user.password, 'password'));
  await submit.click();
  const code = page.locator('[name="code"]');
  const back = page.waitForURL(inApp);
  if (
    await Promise.race([
      code.waitFor().then(
        () => true,
        () => false,
      ),
      back.then(
        () => false,
        () => false,
      ),
    ])
  ) {
    await code.fill(await freshTotp(user));
    await submit.click();
  }
  await expect(page).toHaveURL(inApp);
}

async function freshTotp(user: WebUser): Promise<string> {
  const used = join(workspaceRoot, 'dist/.playwright/apps/web-e2e/totp');
  mkdirSync(used, { recursive: true });
  for (;;) {
    const window = Math.floor(Date.now() / 30_000);
    try {
      writeFileSync(join(used, `${user.login}-${window}`), '', { flag: 'wx' });
      return totp(required(user.totpSecret, 'TOTP secret'), window * 30_000);
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== 'EEXIST') {
        throw e;
      }
      await new Promise((resolve) => setTimeout(resolve, (window + 1) * 30_000 - Date.now()));
    }
  }
}

export async function confirmOperation(page: Page, user = web): Promise<void> {
  await page.locator('[data-test=confirm-login] button').click();
  const zitadel = new URL(process.env['OIDC_ISSUER'] ?? 'http://localhost:8081').host;
  await page.waitForURL((url) => url.host === zitadel);
  await zitadelForm(page, user);
  await expect(page.locator('[data-test=confirm-done]')).toBeVisible();
}

const baseURL = process.env['BASE_URL'] ?? 'http://localhost:4200';

const inApp = (url: URL): boolean =>
  url.origin === new URL(baseURL).origin && !/^\/(login|callback)/.test(url.pathname) && !url.searchParams.has('code');

function required(value: string, what: string): string {
  if (!value) {
    throw new Error(`the ${what} is not set (web / web2 from organization seed-e2e)`);
  }
  return value;
}

export function totp(secret: string, now = Date.now()): string {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const c of secret.replace(/[\s=]/g, '').toUpperCase()) {
    bits += alphabet.indexOf(c).toString(2).padStart(5, '0');
  }
  const key = Buffer.from(bits.match(/.{8}/g)?.map((b) => parseInt(b, 2)) ?? []);
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(now / 30_000)));
  const mac = createHmac('sha1', key).update(counter).digest();
  const offset = mac[mac.length - 1] & 0xf;
  return ((mac.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).toString().padStart(6, '0');
}

export async function pageAs(browser: Browser, user: WebUser, path: string): Promise<Page> {
  const context = await browser.newContext({
    baseURL,
    ignoreHTTPSErrors: baseURL.startsWith('https://'),
    locale: 'pl-PL',
    timezoneId: 'Europe/Warsaw',
    storageState: join(workspaceRoot, `dist/.playwright/apps/web-e2e/session-${user.login}.json`),
  });
  const page = await context.newPage();
  await signIn(page, path, user);
  return page;
}
