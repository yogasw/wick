import test from 'node:test';
import assert from 'node:assert/strict';
import {deltaProgress, rawStatusJSON, safeRawStatus} from '../src/status-detail.ts';

const now = 1_800_000_000_000, sec = now / 1000;
const rb = (over: Record<string, unknown> = {}) => ({role: 'source', sourceNode: 'node-a', validatorNode: 'node-a',
  validatorMode: 'same-node-r2-restore-v1', operationId: 'op-1', proposalSHA256: 'a'.repeat(64), status: 'staging',
  issuedAt: sec - 600, expiresAt: sec + 3600, prior: {}, target: {snapshotId: 's', generation: 1, keyEpoch: 2, policyEpoch: 2},
  progress: {verifiedChunks: 3, totalChunks: 10, verifiedBytes: 300, totalBytes: 1000, checkedAt: sec - 10}, ...over}) as any;

test('raw status hides credentials, tickets and object keys but keeps epochs and codes', () => {
  const raw = safeRawStatus({token: 'x', ticket: 't', bucketName: 'b', objectKey: 'k', nested: [{apiKey: 'z', keyEpoch: 3,
    reason: 'signer_unavailable'}]}) as any;
  assert.equal(raw.token, '[hidden]');
  assert.equal(raw.ticket, '[hidden]');
  assert.equal(raw.bucketName, '[hidden]');
  assert.equal(raw.objectKey, '[hidden]');
  assert.equal(raw.nested[0].apiKey, '[hidden]');
  assert.equal(raw.nested[0].keyEpoch, 3);
  assert.equal(raw.nested[0].reason, 'signer_unavailable');
  assert.equal(rawStatusJSON(undefined), 'null');
});

test('upload stage reports x/N, percent and no stuck reason while fresh', () => {
  const v = deltaProgress({rebaseline: rb()}, true, now)!;
  assert.equal(v.stage, 'upload');
  assert.deepEqual([v.stages[0].done, v.stages[0].total, v.stages[0].state], [3, 10, 'running']);
  assert.equal(v.percent, 7.5);
  assert.equal(v.stuckReason, null);
  assert.equal(v.uploading, true);
  assert.equal(v.lastActivity, (sec - 10) * 1000);
});

test('stuck reason codes: stale upload, unavailable, blocked with auto reason, window ended', () => {
  assert.equal(deltaProgress({rebaseline: rb({progress: {verifiedChunks: 3, totalChunks: 10, verifiedBytes: 300,
    totalBytes: 1000, checkedAt: sec - 600}})}, true, now)!.stuckReason, 'no-recent-progress');
  assert.equal(deltaProgress({rebaseline: rb()}, false, now)!.stuckReason, 'status-unavailable');
  assert.equal(deltaProgress({rebaseline: rb({status: 'blocked'}), rebaselineAuto: {operationId: 'op-1',
    reason: 'signer_unavailable', at: sec}}, true, now)!.stuckReason, 'signer_unavailable');
  assert.equal(deltaProgress({rebaseline: rb({status: 'approved', progress: undefined, expiresAt: sec - 1})}, true, now)!.stuckReason,
    'approval-window-ended');
});

test('active rebaseline waits on physical delta initialize until the node reports a verified cycle', () => {
  const committed = {manifestSHA256: 'b'.repeat(64), receiptSHA256: 'c'.repeat(64), validatedAt: sec - 100, activatedAt: sec - 50};
  const base = {rebaseline: rb({status: 'active', committed, progress: {verifiedChunks: 10, totalChunks: 10, verifiedBytes: 1000,
    totalBytes: 1000, checkedAt: sec - 200}})};
  const running = deltaProgress({...base, nativeRuntime: {physicalDelta: 'syncing', r2Restore: 'off', logicalSync: 'off', observedAt: now}} as any, true, now)!;
  assert.equal(running.stage, 'initialize');
  assert.deepEqual(running.stages.map(s => s.state), ['done', 'done', 'done', 'running']);
  assert.equal(running.percent, 75);
  const done = deltaProgress({...base, nativeRuntime: {physicalDelta: 'cycle-verified', r2Restore: 'off', logicalSync: 'off', observedAt: now}} as any, true, now)!;
  assert.equal(done.stage, 'complete');
  assert.equal(done.percent, 100);
  const paused = deltaProgress({...base, nativeRuntime: {physicalDelta: 'paused', r2Restore: 'off', logicalSync: 'off', observedAt: now}} as any, true, now)!;
  assert.equal(paused.stuckReason, 'paused');
});
