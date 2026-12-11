import { expect, Page } from '@playwright/test';
import { createHmac } from 'node:crypto';

/**
 * The app keeps OIDC tokens in sessionStorage, which `storageState` does not save. The saved state carries the
 * Zitadel session cookie instead, so "Zaloguj" comes back from Zitadel without the form.
 */
export async function signIn(page: Page, path = '/'): Promise<void> {
  await page.goto('/login');
  await page.getByRole('button', { name: 'Zaloguj' }).click();
  await zitadelForm(page);
  await page.waitForURL(inApp);
  if (path !== '/') {
    await page.goto(path);
  }
}

/** Fills the Zitadel login v1 form when Zitadel shows it (no session yet). */
export async function zitadelForm(page: Page): Promise<void> {
  const zitadel = new URL(process.env['OIDC_ISSUER'] ?? 'http://localhost:8081').host;
  await page.waitForURL((url) => url.host === zitadel || inApp(url));
  if (new URL(page.url()).host !== zitadel) {
    return;
  }
  await page.locator('#loginName').fill(process.env['E2E_WEB_LOGIN'] ?? 'e2e-web');
  await page.locator('#submit-button').click();
  await page.locator('#password').fill(required('E2E_WEB_PASSWORD'));
  await page.locator('#submit-button').click();
  const code = page.locator('#code');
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
    await code.fill(totp(required('E2E_WEB_TOTP_SECRET')));
    await page.locator('#submit-button').click();
  }
  await expect(page).toHaveURL(/localhost:4200/);
}

const inApp = (url: URL): boolean => url.port === '4200' && !/^\/(login|callback)/.test(url.pathname);

function required(name: string): string {
  const value = process.env[name];
  if (!value) {
    throw new Error(`${name} is not set (web from organization seed-e2e)`);
  }
  return value;
}

/** RFC 6238 code (SHA-1, 30 s, 6 digits) from a base32 secret. */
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
