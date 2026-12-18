export const DRIFT_MS = 2 * 60 * 1000;

export type Anchor = { serverTime: number; elapsed: number };

export type Stamp = { at: number; deviceTime: number; uncertainTime: boolean; drift: boolean };

export function stamp(anchor: Anchor | null, elapsed: number, deviceTime: number): Stamp {
  if (!anchor) {
    return { at: deviceTime, deviceTime, uncertainTime: true, drift: false };
  }
  const at = anchor.serverTime + (elapsed - anchor.elapsed);
  return { at, deviceTime, uncertainTime: false, drift: Math.abs(at - deviceTime) > DRIFT_MS };
}
