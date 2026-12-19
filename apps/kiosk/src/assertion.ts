import { utf8Base64Url } from './bytes';

export type DeviceIdentity = { subject: string; keyId: string; issuer: string };

export function assertionInput(identity: DeviceIdentity, nowSeconds: number): string {
  const header = { alg: 'RS256', typ: 'JWT', kid: identity.keyId };
  const claims = {
    iss: identity.subject,
    sub: identity.subject,
    aud: identity.issuer,
    iat: nowSeconds,
    exp: nowSeconds + 3600,
  };
  return `${utf8Base64Url(JSON.stringify(header))}.${utf8Base64Url(JSON.stringify(claims))}`;
}
