import { fromBase64, toBase64Url, uuidV7 } from './bytes';

test('base64url round trip keeps bytes, standard base64 with padding also decodes', () => {
  const bytes = Uint8Array.from([0, 251, 255, 62, 63, 1]);

  expect(fromBase64(toBase64Url(bytes))).toEqual(bytes);
  expect(fromBase64('APv/Pj8B')).toEqual(bytes);
});

test('uuidV7 carries the millisecond timestamp, version 7 and the RFC variant', () => {
  const id = uuidV7(Date.parse('2026-12-10T08:00:00Z'), new Uint8Array(10).fill(255));

  expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  expect(parseInt(id.replace(/-/g, '').slice(0, 12), 16)).toBe(Date.parse('2026-12-10T08:00:00Z'));
  expect(uuidV7(1, new Uint8Array(10)) < uuidV7(2, new Uint8Array(10))).toBe(true);
});
