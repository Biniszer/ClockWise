import { readPairingQr } from './pairingQr';

test('a pairing QR carries the server address and the code', () => {
  expect(readPairingQr('{"url":"https://clockwise.example.com/","code":"ABCD-EFGH"}')).toEqual({
    url: 'https://clockwise.example.com',
    code: 'ABCD-EFGH',
  });
});

test('a bare code or a QR with an unusable address is not a pairing QR', () => {
  expect(readPairingQr('ABCD-EFGH')).toBeNull();
  expect(readPairingQr('12345678')).toBeNull();
  expect(readPairingQr('{"url":"ftp://x","code":"ABCD-EFGH"}')).toBeNull();
  expect(readPairingQr('{"url":"https://clockwise.example.com"}')).toBeNull();
  expect(readPairingQr('{"url":')).toBeNull();
});
