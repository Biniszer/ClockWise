import { getPublicKeyAsync, signAsync, utils } from '@noble/ed25519';

import { checkBadge } from './badge';
import { toBase64Url } from './bytes';

const person = '0193b3a0-0000-7000-8000-000000000001';
const badge = '0193b3a0-0000-7000-8000-000000000002';
const keyId = '0193b3a0-0000-7000-8000-000000000003';
const at = Date.parse('2026-12-10T08:00:00Z');

function uuidBytes(id: string): number[] {
  return id
    .replace(/-/g, '')
    .match(/../g)!
    .map((h) => parseInt(h, 16));
}

async function issue(secret: Uint8Array, key = keyId): Promise<string> {
  const payload = Uint8Array.from([1, ...uuidBytes(person), ...uuidBytes(badge), ...uuidBytes(key)]);
  const signature = await signAsync(payload, secret);
  return toBase64Url(Uint8Array.from([...payload, ...signature]));
}

async function keys(secret: Uint8Array) {
  const publicKey = btoa(String.fromCharCode(...(await getPublicKeyAsync(secret))));
  return { keys: [{ id: keyId, publicKey }], revokedBadges: [] as { id: string; revokedFrom: string }[] };
}

test('a badge signed by a key from the kiosk config is accepted with its person', async () => {
  const secret = utils.randomSecretKey();

  const result = await checkBadge(await issue(secret), await keys(secret), at);

  expect(result).toEqual({ ok: true, personId: person, badgeId: badge });
});

test('a badge signed by a foreign key is rejected', async () => {
  const secret = utils.randomSecretKey();

  const result = await checkBadge(await issue(utils.randomSecretKey()), await keys(secret), at);

  expect(result).toEqual({ ok: false, reason: 'invalid_signature' });
});

test('a badge naming a key the kiosk does not know is rejected', async () => {
  const secret = utils.randomSecretKey();

  const result = await checkBadge(await issue(secret, '0193b3a0-0000-7000-8000-000000000009'), await keys(secret), at);

  expect(result).toEqual({ ok: false, reason: 'unknown_key' });
});

test('a badge revoked before the scan is rejected, one revoked later is not', async () => {
  const secret = utils.randomSecretKey();
  const config = await keys(secret);
  const qr = await issue(secret);

  config.revokedBadges = [{ id: badge, revokedFrom: '2026-12-10T07:00:00Z' }];
  expect(await checkBadge(qr, config, at)).toEqual({ ok: false, reason: 'revoked' });

  config.revokedBadges = [{ id: badge, revokedFrom: '2026-12-10T09:00:00Z' }];
  expect((await checkBadge(qr, config, at)).ok).toBe(true);
});

test('text that is not a v1 badge is unreadable', async () => {
  const config = await keys(utils.randomSecretKey());

  expect(await checkBadge('hello', config, at)).toEqual({ ok: false, reason: 'unreadable' });
  expect(await checkBadge('!!!', config, at)).toEqual({ ok: false, reason: 'unreadable' });
});
