import assert from 'node:assert/strict';
import { test } from 'node:test';
import { relativeTime, nodeHealth, summarizeNodes, mappingRecordSummary } from '../src/owner-view.ts';

const now = 1_760_000_000_000;
const node = (over) => ({ id: 'n', revokedAt: null, lastSeen: null, ...over });

test('relative time reads naturally in both directions', () => {
  assert.equal(relativeTime(null, now), '');
  assert.equal(relativeTime(now - 10_000, now), 'just now');
  assert.equal(relativeTime(now - 5 * 60_000, now), '5 minutes ago');
  assert.equal(relativeTime(now - 3 * 3_600_000, now), '3 hours ago');
  assert.equal(relativeTime(now - 2 * 86_400_000, now), '2 days ago');
  assert.equal(relativeTime(now + 4 * 60_000, now), 'in 4 minutes');
});

test('node health and summary count each node once', () => {
  const nodes = [
    node({ revokedAt: now - 1 }),
    node({}),
    node({ lastSeen: now - 60_000 }),
    node({ lastSeen: now - 2 * 86_400_000 }),
  ];
  assert.deepEqual(nodes.map((n) => nodeHealth(n, now)), ['revoked', 'never', 'recent', 'quiet']);
  assert.deepEqual(summarizeNodes(nodes, now), { total: 4, active: 3, revoked: 1, never: 1, quiet: 1 });
});

test('mapping scope counts distinct proposed records by component without claiming equality', () => {
  const keys = [
    {dataset:'connector-settings', id:'a'},
    {dataset:'connector-definitions', id:'a'},
    {dataset:'connector-settings', id:'b'},
    {dataset:'connector-settings', id:'b'},
  ];
  assert.deepEqual(mappingRecordSummary(keys), [
    {dataset:'connector-definitions',records:1},
    {dataset:'connector-settings',records:2},
  ]);
  assert.deepEqual(mappingRecordSummary(null), []);
});
