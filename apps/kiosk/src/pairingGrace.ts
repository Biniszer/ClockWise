export const PAIRING_GRACE_MS = 120_000;
export const SYNC_MS = 30_000;
export const GRACE_SYNC_MS = 3_000;

export function forgetsPairing(code: string | null, pairedAt: number | null, now: number): boolean {
  if (code === 'device_blocked') {
    return true;
  }
  if (code === 'unknown_device') {
    return pairedAt === null || now - pairedAt >= PAIRING_GRACE_MS;
  }
  return false;
}

export function syncInterval(pairedAt: number | null, now: number): number {
  return pairedAt !== null && now - pairedAt < PAIRING_GRACE_MS ? GRACE_SYNC_MS : SYNC_MS;
}
