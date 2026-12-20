const accountPattern = /^[a-f0-9]{32}$/i;
const bucketPattern = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/;

export function r2BucketLinks(account, staging, immutable) {
  if (typeof account !== 'string' || !accountPattern.test(account)) return [];
  return [
    ['staging', 'Test uploads', staging],
    ['immutable', 'Final test snapshots', immutable],
  ].flatMap(([key, label, name]) =>
    typeof name === 'string' && bucketPattern.test(name)
      ? [{ key, label, name, href: `https://dash.cloudflare.com/${account}/r2/default/buckets/${name}` }]
      : []);
}

export function readR2Usage(config, bucket) {
  try {
    const map = JSON.parse(config);
    if (!map || !Object.hasOwn(map, bucket)) return null;
    const item = map[bucket];
    if (!item || !Number.isSafeInteger(item.bytes) || item.bytes < 0
      || !Number.isSafeInteger(item.count) || item.count < 0
      || typeof item.at !== 'string' || !Number.isFinite(Date.parse(item.at))) return null;
    return { bytes: item.bytes, count: item.count, at: Date.parse(item.at) };
  } catch {
    return null;
  }
}

export function formatR2Bytes(bytes) {
  let value = bytes;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return new Intl.NumberFormat('en', { maximumFractionDigits: unit === 0 ? 0 : 1 }).format(value) + ' ' + units[unit];
}
