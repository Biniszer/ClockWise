export type PairingScan = { code: string; url?: string };

export function readPairingQr(text: string): { code: string; url: string } | null {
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
      return { code: value.code, url: value.url.replace(/\/+$/, '') };
    }
  } catch {
    return null;
  }
  return null;
}
