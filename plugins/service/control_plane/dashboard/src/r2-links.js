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
