import { assertionInput } from './assertion';
import { fromBase64 } from './bytes';

test('the JWT Profile assertion names the device as issuer and subject and the IdP as audience', () => {
  const input = assertionInput({ subject: 'device-1', keyId: 'key-1', issuer: 'http://localhost:8081' }, 1_000);

  const [header, claims] = input.split('.').map((part) => JSON.parse(new TextDecoder().decode(fromBase64(part))));

  expect(header).toEqual({ alg: 'RS256', typ: 'JWT', kid: 'key-1' });
  expect(claims).toEqual({ iss: 'device-1', sub: 'device-1', aud: 'http://localhost:8081', iat: 1_000, exp: 4_600 });
});
