import { forgetsPairing, syncInterval, PAIRING_GRACE_MS, SYNC_MS, GRACE_SYNC_MS } from './pairingGrace';

test('device_blocked always forgets the pairing, even inside the grace window', () => {
  expect(forgetsPairing('device_blocked', 1000, 5000)).toBe(true);
  expect(forgetsPairing('device_blocked', null, 5000)).toBe(true);
  expect(forgetsPairing('device_blocked', 1000, 1000 + PAIRING_GRACE_MS + 1)).toBe(true);
});

test('unknown_device inside the grace window does not forget the pairing', () => {
  expect(forgetsPairing('unknown_device', 1000, 1000 + 5000)).toBe(false);
});

test('unknown_device forgets exactly at the grace boundary and after it', () => {
  expect(forgetsPairing('unknown_device', 1000, 1000 + PAIRING_GRACE_MS)).toBe(true);
  expect(forgetsPairing('unknown_device', 1000, 1000 + PAIRING_GRACE_MS + 1)).toBe(true);
});

test('unknown_device with no recorded pairing time forgets immediately', () => {
  expect(forgetsPairing('unknown_device', null, 5000)).toBe(true);
});

test('any other code never forgets the pairing', () => {
  expect(forgetsPairing('ok', 1000, 1000 + PAIRING_GRACE_MS + 1)).toBe(false);
  expect(forgetsPairing(null, 1000, 1000 + PAIRING_GRACE_MS + 1)).toBe(false);
  expect(forgetsPairing(null, null, 5000)).toBe(false);
});

test('syncInterval is faster inside the grace window and slower otherwise', () => {
  expect(syncInterval(1000, 1000 + 5000)).toBe(GRACE_SYNC_MS);
  expect(syncInterval(1000, 1000 + PAIRING_GRACE_MS)).toBe(SYNC_MS);
  expect(syncInterval(null, 5000)).toBe(SYNC_MS);
});
