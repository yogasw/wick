// Owner-configured navigation metadata only, never device authentication or
// a server request target. Accept one canonical public HTTPS DNS origin.
export function canonicalWickAdminOrigin(value: unknown): string | null {
  if (typeof value !== 'string' || value.length > 261) return null;
  try {
    const url = new URL(value);
    const labels = url.hostname.split('.');
    const tld = labels.at(-1) ?? '';
    const label = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
    return value === url.origin && url.protocol === 'https:' && !url.port &&
      labels.length > 1 && /^[a-z]{2,63}$/.test(tld) &&
      !['local', 'localhost', 'internal'].includes(tld) &&
      labels.every(part => label.test(part)) ? url.origin : null;
  } catch {
    return null;
  }
}
