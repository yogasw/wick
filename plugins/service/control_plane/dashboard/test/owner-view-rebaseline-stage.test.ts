import test from 'node:test';
import assert from 'node:assert/strict';
import {deviceDeltaStageLabel, rebaselinePeer} from '../src/owner-view.ts';
import {physicalRuntimeLabels} from '../../sync/native-runtime-observation.ts';

const now = 1_800_000_000_000;
const rb = (over: Record<string, unknown> = {}) => ({role: 'source', sourceNode: 'node-a', validatorNode: 'node-a',
  validatorMode: 'same-node-r2-restore-v1', operationId: 'op-1', proposalSHA256: 'a'.repeat(64), status: 'staged',
  issuedAt: now / 1000 - 600, expiresAt: now / 1000 + 3600, committed: {manifestSHA256: 'b'.repeat(64), receiptSHA256: 'c'.repeat(64)}, ...over});
const node = (code: string, r: any) => ({id: 'node-a', revokedAt: null, heartbeatStatus: 'current', nativeRuntime: {physicalDelta: code}, rebaseline: r}) as any;

test('same-node custody: the device is its own rebaseline peer', () => {
  const n = node('rebaseline-in-progress', rb());
  assert.equal(rebaselinePeer(n, [n]), n);
  assert.equal(rebaselinePeer({...n, revokedAt: 1}, [n]), null);
  // Detached mode still requires a distinct matching validator row.
  const d = node('rebaseline-in-progress', rb({validatorMode: 'detached-r2-restore-v1', validatorNode: 'node-b'}));
  assert.equal(rebaselinePeer(d, [d]), null);
});

test('DB delta names the next rebaseline stage instead of a layout review', () => {
  for (const code of ['rebaseline-in-progress', 'layout-review']) {
    const n = node(code, rb());
    const base = physicalRuntimeLabels[code as keyof typeof physicalRuntimeLabels];
    assert.equal(deviceDeltaStageLabel(base, n, true, now), 'New baseline · snapshot committed · detached validation next');
    assert.equal(deviceDeltaStageLabel(base, n, false, now), base);
  }
  const v = node('rebaseline-in-progress', rb({status: 'validated'}));
  assert.match(deviceDeltaStageLabel(physicalRuntimeLabels['rebaseline-in-progress'], v, true, now), /activation next/);
  // A stale runtime (base not the fresh label) is never refined.
  assert.equal(deviceDeltaStageLabel('Status stale', node('rebaseline-in-progress', rb()), true, now), 'Status stale');
  // A real layout review after an activated rebaseline stays a layout review.
  const a = node('layout-review', rb({status: 'active', committed: {manifestSHA256: 'b'.repeat(64), receiptSHA256: 'c'.repeat(64), activatedAt: now / 1000 - 60}}));
  assert.equal(deviceDeltaStageLabel(physicalRuntimeLabels['layout-review'], a, true, now), physicalRuntimeLabels['layout-review']);
});
