import { stamp } from './stamp';

const seconds = 1000;

test('T-14: scan time comes from the server anchor plus elapsed counter, a far device clock flags drift', () => {
  const anchor = { serverTime: Date.parse('2026-12-10T08:00:00Z'), elapsed: 1000 * seconds };

  const result = stamp(anchor, 1600 * seconds, Date.parse('2026-12-10T07:05:00Z'));

  expect(new Date(result.at).toISOString()).toBe('2026-12-10T08:10:00.000Z');
  expect(new Date(result.deviceTime).toISOString()).toBe('2026-12-10T07:05:00.000Z');
  expect(result).toMatchObject({ uncertainTime: false, drift: true });
});

test('T-15: without an anchor after a restart the device clock is used and the time is uncertain', () => {
  const result = stamp(null, 5 * seconds, Date.parse('2026-12-10T09:00:00Z'));

  expect(new Date(result.at).toISOString()).toBe('2026-12-10T09:00:00.000Z');
  expect(result).toMatchObject({ uncertainTime: true, drift: false });
});

test('a device clock within the threshold does not flag drift', () => {
  const anchor = { serverTime: Date.parse('2026-12-10T08:00:00Z'), elapsed: 0 };

  const result = stamp(anchor, 60 * seconds, Date.parse('2026-12-10T08:02:00Z'));

  expect(result.drift).toBe(false);
});
