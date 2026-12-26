import test from 'node:test';
import assert from 'node:assert/strict';
import { matchesActiveRebaselineJoinPin } from './workspace-recovery-join-pin.ts';
import type { JoinRestoreIntent } from '../sync/join-r2-restore-policy.ts';
const H = (c: string) => c.repeat(64);
test('new active Join uses independently verified exact successor pin, never a substituted key/schema or prior receipt', () => {
  const i: JoinRestoreIntent = {
    kind: 'r2-existing-baseline',
    workspace: 'lab',
    graphId: H('1'),
    ticketHash: 'A'.repeat(43),
    sourceNode: 'source',
    recipientNode: 'recipient',
    sourceRecoveryFingerprint: H('2'),
    recipientFingerprint: 'B'.repeat(43),
    recipientRecoveryFingerprint: H('3'),
    dataset: 'all',
    manifestDigest: H('4'),
    receiptDigest: H('5'),
    generation: 1,
    keyEpoch: 3,
    policyEpoch: 4,
    expiresAt: Date.now() + 1000,
    workspaceRecoveryFingerprint: H('6'),
    workspaceRecoveryEnvelopeSHA256: H('7'),
    workspaceRecoveryKeyId: 'rb-data-' + H('8')
  };
  const schema = H('9'),
    p = {
      workspace: i.workspace,
      sourceNode: i.sourceNode,
      graphId: i.graphId,
      manifestDigest: i.manifestDigest,
      receiptDigest: i.receiptDigest,
      keyId: i.workspaceRecoveryKeyId,
      keyEpoch: i.keyEpoch,
      policyEpoch: i.policyEpoch,
      recoveryFingerprint: i.sourceRecoveryFingerprint,
      schemaDigest: schema,
      workspaceRecoveryFingerprint: i.workspaceRecoveryFingerprint,
      workspaceRecoveryEnvelopeSHA256: i.workspaceRecoveryEnvelopeSHA256
    };
  assert.equal(matchesActiveRebaselineJoinPin(i, p, schema), true);
  for (const k of Object.keys(p))
    assert.equal(matchesActiveRebaselineJoinPin(i, { ...p, [k]: 'different' }, schema), false, k);
  assert.equal(matchesActiveRebaselineJoinPin(i, { ...p, unreviewed: true }, schema), false);
  assert.equal(matchesActiveRebaselineJoinPin(i, p, H('a')), false);
  assert.equal(
    matchesActiveRebaselineJoinPin({ ...i, workspaceRecoveryKeyId: 'old' }, p, schema),
    false
  );
  assert.equal(matchesActiveRebaselineJoinPin(i, null, schema), false);
  const target=H('f'),next={...p,schemaDigest:target,priorSchemaDigest:schema};
  assert.equal(matchesActiveRebaselineJoinPin(i,next,schema),true);
  assert.equal(matchesActiveRebaselineJoinPin(i,{...next,priorSchemaDigest:H('e')},schema),false);
  assert.equal(matchesActiveRebaselineJoinPin(i,{...next,schemaDigest:'bad'},schema),false);
  assert.equal(matchesActiveRebaselineJoinPin(i,{...p,schemaDigest:target},schema),false);
  assert.equal(matchesActiveRebaselineJoinPin(i,{...next,manifestDigest:H('a')},schema),false);
});
