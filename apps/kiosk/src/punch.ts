import { queuedEvent, type QueuedEvent } from './queue';
import type { Stamp } from './stamp';

export const SELECTION_MS = 10_000;

export const KINDS = [
  'in',
  'out',
  'break_start',
  'break_end',
  'private_out',
  'private_return',
  'business_out',
  'business_return',
] as const;

export type Kind = (typeof KINDS)[number];

export type Pending = { qr: string; personId: string; stamp: Stamp; scannedElapsed: number };

export function expired(pending: Pending, elapsed: number): boolean {
  return elapsed - pending.scannedElapsed >= SELECTION_MS;
}

export function choose(pending: Pending, kind: Kind, elapsed: number, id: string): QueuedEvent | null {
  return expired(pending, elapsed) ? null : queuedEvent(id, pending.qr, kind, pending.stamp);
}
