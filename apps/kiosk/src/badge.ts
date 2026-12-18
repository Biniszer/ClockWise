import { verifyAsync } from '@noble/ed25519';

import { fromBase64, uuidFromBytes } from './bytes';

const QR_VERSION = 1;
const PAYLOAD_SIZE = 49;
const QR_SIZE = PAYLOAD_SIZE + 64;

export type BadgeKeys = {
  keys: { id: string; publicKey: string }[];
  revokedBadges: { id: string; revokedFrom: string }[];
};

export type BadgeCheck =
  | { ok: true; personId: string; badgeId: string }
  | { ok: false; reason: 'unreadable' | 'unknown_key' | 'invalid_signature' | 'revoked' };

function decode(qr: string): Uint8Array | null {
  try {
    const raw = fromBase64(qr);
    return raw.length === QR_SIZE && raw[0] === QR_VERSION ? raw : null;
  } catch {
    return null;
  }
}

export async function checkBadge(qr: string, config: BadgeKeys, at: number): Promise<BadgeCheck> {
  const raw = decode(qr);
  if (!raw) {
    return { ok: false, reason: 'unreadable' };
  }
  const personId = uuidFromBytes(raw.subarray(1, 17));
  const badgeId = uuidFromBytes(raw.subarray(17, 33));
  const keyId = uuidFromBytes(raw.subarray(33, 49));
  const key = config.keys.find((k) => k.id === keyId);
  if (!key) {
    return { ok: false, reason: 'unknown_key' };
  }
  const publicKey = fromBase64(key.publicKey);
  const valid =
    publicKey.length === 32 &&
    (await verifyAsync(raw.subarray(PAYLOAD_SIZE), raw.subarray(0, PAYLOAD_SIZE), publicKey).catch(() => false));
  if (!valid) {
    return { ok: false, reason: 'invalid_signature' };
  }
  if (config.revokedBadges.some((r) => r.id === badgeId && Date.parse(r.revokedFrom) <= at)) {
    return { ok: false, reason: 'revoked' };
  }
  return { ok: true, personId, badgeId };
}
