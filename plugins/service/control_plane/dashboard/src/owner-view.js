// Pure helpers for the owner dashboard view. Kept outside the component so
// node --test can cover them without a browser.

export const STALE_AFTER_MS = 5 * 60_000;
export const QUIET_AFTER_MS = 24 * 60 * 60_000;

const units = [
  [365 * 24 * 3_600_000, 'tahun'],
  [30 * 24 * 3_600_000, 'bulan'],
  [24 * 3_600_000, 'hari'],
  [3_600_000, 'jam'],
  [60_000, 'menit'],
];

export function relativeTime(time, now) {
  if (time === null || time === undefined) return '';
  const diff = now - time;
  const span = Math.abs(diff);
  if (span < 60_000) return 'baru saja';
  for (const [size, name] of units) {
    if (span >= size) {
      const count = Math.floor(span / size);
      return diff >= 0 ? count + ' ' + name + ' lalu' : 'dalam ' + count + ' ' + name;
    }
  }
  return 'baru saja';
}

// Heartbeat health for one node: revoked, never seen, quiet (no heartbeat
// for a day) or recent. Purely informational; the registry decides access.
export function nodeHealth(node, now) {
  if (node.revokedAt !== null) return 'revoked';
  if (node.lastSeen === null) return 'never';
  return now - node.lastSeen > QUIET_AFTER_MS ? 'quiet' : 'recent';
}

export function summarizeNodes(nodes, now) {
  const out = { total: nodes.length, active: 0, revoked: 0, never: 0, quiet: 0 };
  for (const node of nodes) {
    const health = nodeHealth(node, now);
    if (health === 'revoked') out.revoked++;
    else {
      out.active++;
      if (health === 'never') out.never++;
      if (health === 'quiet') out.quiet++;
    }
  }
  return out;
}
