export type PairingScan = { code: string; url?: string; ca?: string };

export function readPairingQr(text: string): { code: string; url: string; ca?: string } | null {
  try {
    const value: unknown = JSON.parse(text);
    if (
      typeof value === 'object' &&
      value !== null &&
      'code' in value &&
      'url' in value &&
      typeof value.code === 'string' &&
      typeof value.url === 'string' &&
      /^https?:\/\/\S+$/.test(value.url)
    ) {
      const url = value.url.replace(/\/+$/, '');
      if ('ca' in value) {
        if (typeof value.ca !== 'string' || !/^[0-9a-f]{64}$/.test(value.ca)) {
          return null;
        }
        return { code: value.code, url, ca: value.ca };
      }
      return { code: value.code, url };
    }
  } catch {
    return null;
  }
  return null;
}
