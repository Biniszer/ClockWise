import { hashes } from '@noble/ed25519';
import * as Crypto from 'expo-crypto';
import { openDatabaseAsync } from 'expo-sqlite';
import Storage from 'expo-sqlite/kv-store';

import KioskDevice from '../modules/kiosk-device';
import { DefaultApi as AttendanceApi, Configuration, type KioskEvent } from './api/attendance';
import {
  Configuration as OrganizationConfiguration,
  DefaultApi as OrganizationApi,
  type Pairing,
} from './api/organization';
import { assertionInput } from './assertion';
import { type BadgeCheck, type BadgeKeys, checkBadge } from './badge';
import { uuidV7 } from './bytes';
import { forgetsPairing } from './pairingGrace';
import { choose, type Kind, type Pending } from './punch';
import { flush, openQueue, type QueuedEvent } from './queue';
import { type Anchor, stamp } from './stamp';

hashes.sha512Async = async (message) =>
  new Uint8Array(await Crypto.digest(Crypto.CryptoDigestAlgorithm.SHA512, message as Uint8Array<ArrayBuffer>));

const DEFAULT_API_URL = process.env.EXPO_PUBLIC_API_URL ?? 'http://localhost:8088';

const PAIRING = 'pairing';
const PAIRED_AT = 'paired-at';
const BADGE_KEYS = 'badge-keys';
const API_URL = 'api-url';
const DEVICE_NAME = 'device-name';

let anchor: Anchor | null = null;
let token: { value: string; expiresAt: number } | null = null;

const queue = openDatabaseAsync('kiosk.db').then(openQueue);

export function currentPairing(): Pairing | null {
  const raw = Storage.getItemSync(PAIRING);
  return raw ? JSON.parse(raw) : null;
}

export function pairedAt(): number | null {
  const raw = Storage.getItemSync(PAIRED_AT);
  return raw ? Number(raw) : null;
}

export function currentAnchor(): Anchor | null {
  return anchor;
}

function apiUrl(): string {
  return Storage.getItemSync(API_URL) ?? DEFAULT_API_URL;
}

export function deviceName(): string | null {
  return Storage.getItemSync(DEVICE_NAME);
}

export async function pair(code: string, url = DEFAULT_API_URL): Promise<void> {
  const publicKey = await KioskDevice.createKey();
  const pairing = await new OrganizationApi(
    new OrganizationConfiguration({ basePath: `${url}/organization` }),
  ).pairDevice({
    pairingRequest: { code: code.trim(), publicKey },
  });
  Storage.setItemSync(API_URL, url);
  Storage.setItemSync(PAIRING, JSON.stringify(pairing));
  Storage.setItemSync(PAIRED_AT, String(Date.now()));
  token = null;
}

async function accessToken(pairing: Pairing): Promise<string> {
  if (token && token.expiresAt > Date.now()) {
    return token.value;
  }
  const input = assertionInput(pairing, Math.floor(Date.now() / 1000));
  const assertion = `${input}.${await KioskDevice.sign(input)}`;
  const response = await fetch(`${pairing.issuer}/oauth/v2/token`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({
      grant_type: 'urn:ietf:params:oauth:grant-type:jwt-bearer',
      assertion,
      scope: `openid urn:zitadel:iam:org:project:id:${pairing.projectId}:aud`,
    }).toString(),
  });
  const body = await response.json();
  if (!response.ok || !body.access_token) {
    throw new Error(`token refused (${response.status}): ${body.error ?? ''}`);
  }
  token = { value: body.access_token, expiresAt: Date.now() + (body.expires_in - 60) * 1000 };
  return token.value;
}

function attendance(pairing: Pairing): AttendanceApi {
  return new AttendanceApi(
    new Configuration({ basePath: `${apiUrl()}/attendance`, accessToken: () => accessToken(pairing) }),
  );
}

export async function problemCode(error: unknown): Promise<string | null> {
  if (!(error instanceof Error) || error.name !== 'ResponseError' || !('response' in error)) {
    return null;
  }
  try {
    return (await (error as { response: Response }).response.json()).code ?? null;
  } catch {
    return null;
  }
}

export async function sync(): Promise<number> {
  const pairing = currentPairing();
  if (!pairing) {
    return 0;
  }
  const api = attendance(pairing);
  try {
    const server = await api.getAnchor();
    anchor = { serverTime: server.serverTime.getTime(), elapsed: KioskDevice.elapsedRealtime() };
    const config = await api.getKioskConfig();
    const keys: BadgeKeys = {
      keys: config.keys,
      revokedBadges: config.revokedBadges.map((r) => ({ id: r.id, revokedFrom: r.revokedFrom.toISOString() })),
    };
    Storage.setItemSync(BADGE_KEYS, JSON.stringify(keys));
    Storage.setItemSync(DEVICE_NAME, config.name);
    return await flush(
      await queue,
      (events) => submit(api, events),
      () => new Date(),
    );
  } catch (error) {
    const code = await problemCode(error);
    if (forgetsPairing(code, pairedAt(), Date.now())) {
      Storage.removeItemSync(PAIRING);
      Storage.removeItemSync(PAIRED_AT);
      token = null;
    }
    throw error;
  }
}

async function submit(api: AttendanceApi, events: QueuedEvent[]) {
  const batch: KioskEvent[] = events.map((e) => ({
    id: e.id,
    qr: e.qr,
    kind: e.kind as KioskEvent['kind'],
    at: new Date(e.at),
    deviceTime: new Date(e.deviceTime),
    uncertainTime: e.uncertainTime,
  }));
  return (await api.submitKioskEvents({ kioskBatch: { events: batch } })).results;
}

export async function scan(
  qr: string,
): Promise<{ pending: Pending } | { rejected: Exclude<BadgeCheck, { ok: true }>['reason'] }> {
  const elapsed = KioskDevice.elapsedRealtime();
  const scanned = stamp(anchor, elapsed, Date.now());
  const raw = Storage.getItemSync(BADGE_KEYS);
  const keys: BadgeKeys = raw ? JSON.parse(raw) : { keys: [], revokedBadges: [] };
  const check = await checkBadge(qr, keys, scanned.at);
  if (!check.ok) {
    return { rejected: check.reason };
  }
  return { pending: { qr, personId: check.personId, stamp: scanned, scannedElapsed: elapsed } };
}

export async function record(pending: Pending, kind: Kind): Promise<QueuedEvent | null> {
  const event = choose(pending, kind, KioskDevice.elapsedRealtime(), uuidV7(Date.now(), Crypto.getRandomBytes(10)));
  if (event) {
    await (await queue).append(event);
  }
  return event;
}

export async function queueStats() {
  return (await queue).stats();
}

export const startLockTask = () => KioskDevice.startLockTask();
