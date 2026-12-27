import test from 'node:test';
import assert from 'node:assert/strict';
import {
  parseRebaselineNodeStatus,
  parseRebaselineOverview,
  parseRebaselineReference
} from './rebaseline-owner-view.ts';
test('shared owner inventory rejects false prepared or verified metadata and mismatched counterpart rows', () => {
  const H = (c: string) => c.repeat(64),
    now = 1700000000;
  const base = {
    operationId: H('a'),
    proposalSHA256: H('b'),
    role: 'source',
    sourceNode: 'kilo',
    validatorNode: 'light',
    validatorMode: 'detached-r2-restore-v1',
    status: 'awaiting-owner',
    issuedAt: now - 10,
    expiresAt: now + 300,
    prior: {
      baselineManifestSHA256: H('c'),
      baselineCurrentReceiptSHA256: H('d'),
      headGeneration: 3,
      headReceiptSHA256: H('e'),
      baselineKeyEpoch: 2,
      baselinePolicyEpoch: 2
    },
    target: { snapshotId: 'rb-' + H('a'), generation: 1, keyEpoch: 4, policyEpoch: 4 }
  };
  const committed = { manifestSHA256: H('f'), receiptSHA256: H('1') },
    progress = {
      verifiedChunks: 2,
      totalChunks: 2,
      verifiedBytes: 1048577,
      totalBytes: 1048577,
      checkedAt: now
    };
  assert.deepEqual(
    parseRebaselineReference({
      operationId: base.operationId,
      sourceNode: base.sourceNode,
      proposalSHA256: base.proposalSHA256
    }),
    {
      operationId: base.operationId,
      sourceNode: base.sourceNode,
      proposalSHA256: base.proposalSHA256
    }
  );
  assert.throws(() =>
    parseRebaselineReference({
      operationId: base.operationId,
      sourceNode: base.sourceNode,
      proposalSHA256: base.proposalSHA256,
      approval: 'private'
    })
  );
  const transition={prior:H('2'),target:H('3')};
  const transitionRow={...base,schemaTransition:transition};
  assert.deepEqual(parseRebaselineNodeStatus(transitionRow,now).schemaTransition,transition);
  for(const bad of [{prior:H('2'),target:H('2')},{prior:'bad',target:H('3')},null,undefined])
    assert.throws(()=>parseRebaselineNodeStatus({...base,schemaTransition:bad},now));
  const staged = { ...base, status: 'staged', committed, progress };
  assert.equal(parseRebaselineNodeStatus(staged, now).status, 'staged');
  for (const raw of [
    { ...base, status: 'approved', progress },
    { ...base, status: 'staging', committed },
    { ...staged, committed: { ...committed, receiptSHA256: base.prior.headReceiptSHA256 } },
    { ...staged, committed: { ...committed, validatedAt: now } },
    {
      ...staged,
      status: 'validated',
      committed: { ...committed, validatedAt: now, activatedAt: now }
    },
    { ...staged, progress: { ...progress, totalChunks: 3 } },
    { ...staged, progress: { ...progress, verifiedBytes: 1048576 } },
    { ...staged, progress: { ...progress, checkedAt: base.issuedAt - 1 } },
    { ...staged, committed: { ...committed, recipientEnvelope: 'private' } }
  ])
    assert.throws(() => parseRebaselineNodeStatus(raw, now));
  const active = {
    ...staged,
    status: 'active',
    committed: { ...committed, validatedAt: now - 1, activatedAt: now }
  };
  assert.equal(parseRebaselineNodeStatus(active, now).status, 'active');
  const overview = {
    version: 1,
    workspaceId: 'lab',
    graphId: H('9'),
    ready: true,
    rows: [active, { ...active, role: 'validator' }]
  };
  assert.equal(parseRebaselineOverview(overview, 'lab', overview.graphId, now).rows.length, 2);
  const blocked={...overview,rows:[],blockedStage:'workspace-replica'};
  assert.equal(parseRebaselineOverview(blocked,'lab',overview.graphId,now).blockedStage,'workspace-replica');
  for(const bad of [{...overview,blockedStage:'workspace-replica'},{...blocked,blockedStage:'raw secret'},
    {...blocked,blockedStage:{error:'private'}},{...blocked,extra:'private'}])
    assert.throws(()=>parseRebaselineOverview(bad,'lab',overview.graphId,now));
  assert.throws(() =>
    parseRebaselineOverview({ ...overview, rows: [active] }, 'lab', overview.graphId, now)
  );
  assert.throws(() =>
    parseRebaselineOverview(
      { ...overview, rows: [active, { ...active, role: 'validator', proposalSHA256: H('8') }] },
      'lab',
      overview.graphId,
      now
    )
  );
  assert.throws(() =>
    parseRebaselineOverview({ ...overview, ready: false }, 'lab', overview.graphId, now)
  );
});
