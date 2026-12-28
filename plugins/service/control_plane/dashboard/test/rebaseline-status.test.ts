import test from 'node:test';
import assert from 'node:assert/strict';
import { parseRebaselineStatus, rebaselineRef, rebaselineBlockedLabel } from '../src/rebaseline-status.ts';
import {
  devicePendingApprovals,
  rebaselineApprovalRequired,
  rebaselinePeer
} from '../src/owner-view.ts';
import { loadOwnerOverview } from '../src/owner-client.ts';
import { rebaselineWindowSeconds } from '../../sync/rebaseline-owner-view.ts';
import {envelopeReplicaStages} from '../../sync/key-envelope-contract.ts';
const H = (v: string) => v.repeat(64);
const now = Date.now(),
  sec = Math.floor(now / 1000);
const summary = {
  operationId: H('a'),
  proposalSHA256: H('b'),
  role: 'source',
  sourceNode: 'kilo',
  validatorNode: 'light',
  validatorMode: 'detached-r2-restore-v1',
  status: 'awaiting-owner',
  issuedAt: sec - 30,
  expiresAt: sec + 600,
  prior: {
    baselineManifestSHA256: H('c'),
    baselineCurrentReceiptSHA256: H('d'),
    headGeneration: 3,
    headReceiptSHA256: H('e'),
    baselineKeyEpoch: 2,
    baselinePolicyEpoch: 2
  },
  target: { snapshotId: 'rb-' + H('a'), generation: 1, keyEpoch: 4, policyEpoch: 5 }
};
const parsed = parseRebaselineStatus(summary, 'kilo')!;
const peerStatus = parseRebaselineStatus({ ...summary, role: 'validator' }, 'light')!;
const base = {
  platform: 'linux',
  fingerprint: 'f'.repeat(43),
  createdAt: now - 1000,
  lastSeen: now - 1000,
  revokedAt: null,
  version: 'fixture',
  heartbeatStatus: 'current'
} as const;
const source = { ...base, id: 'kilo', label: 'Kilo', rebaseline: parsed },
  peer = { ...base, id: 'light', label: 'Light', rebaseline: peerStatus };
const infra = {
  workerName: 'fixture',
  workspaceId: 'lab',
  dashboardOrigin: 'https://gate.example.test',
  deviceOrigin: null,
  registry: 'responding',
  commandSigner: false,
  kmsRevoker: false,
  snapshotRevoker: false,
  syncRequests: false,
  ownerPolicyStepUp: true,
  rebaselineOwnerSetup: true
} as const;
test('strict rebaseline inventory summary separates planned snapshot from committed and independently validated receipt', () => {
  assert.ok(parsed);
  assert.deepEqual(rebaselineRef(parsed), {
    operationId: summary.operationId,
    sourceNode: 'kilo',
    proposalSHA256: summary.proposalSHA256
  });
  assert.equal(parsed.committed, undefined);
  assert.equal(parseRebaselineStatus({ ...summary, rawApproval: 'private' }, 'kilo'), null);
  assert.equal(parseRebaselineStatus({ ...summary, role: 'validator' }, 'kilo'), null);
  assert.equal(parseRebaselineStatus({ ...summary, validatorNode: 'kilo' }, 'kilo'), null);
  const sixHourLimit = summary.issuedAt + rebaselineWindowSeconds;
  assert.ok(parseRebaselineStatus({ ...summary, expiresAt: sixHourLimit }, 'kilo'));
  assert.equal(parseRebaselineStatus({ ...summary, expiresAt: sixHourLimit + 1 }, 'kilo'), null);
  assert.equal(
    parseRebaselineStatus(
      { ...summary, target: { ...summary.target, snapshotId: 'foreign' } },
      'kilo'
    ),
    null
  );
  assert.equal(parseRebaselineStatus({ ...summary, status: 'active' }, 'kilo'), null);
  const committed = { manifestSHA256: H('f'), receiptSHA256: H('1') };
  assert.equal(parseRebaselineStatus({ ...summary, committed }, 'kilo'), null);
  const staged = {
    ...summary,
    status: 'staged',
    committed,
    progress: {
      verifiedChunks: 2,
      totalChunks: 2,
      verifiedBytes: 1048577,
      totalBytes: 1048577,
      checkedAt: sec
    }
  };
  assert.ok(parseRebaselineStatus(staged, 'kilo'));
  assert.equal(parseRebaselineStatus({ ...staged, status: 'validated' }, 'kilo'), null);
  assert.equal(
    parseRebaselineStatus(
      { ...staged, status: 'active', committed: { ...committed, validatedAt: sec } },
      'kilo'
    ),
    null
  );
  assert.ok(
    parseRebaselineStatus(
      {
        ...staged,
        status: 'active',
        committed: { ...committed, validatedAt: sec - 1, activatedAt: sec }
      },
      'kilo'
    )
  );
  assert.equal(
    parseRebaselineStatus(
      {
        ...staged,
        status: 'active',
        committed: { ...committed, validatedAt: sec, activatedAt: summary.expiresAt }
      },
      'kilo'
    ),
    null
  );
  assert.equal(
    parseRebaselineStatus(
      {
        ...staged,
        committed: { ...committed, manifestSHA256: summary.prior.baselineManifestSHA256 }
      },
      'kilo'
    ),
    null
  );
  assert.equal(
    parseRebaselineStatus(
      { ...staged, progress: { ...staged.progress, verifiedChunks: 3 } },
      'kilo'
    ),
    null
  );
  assert.equal(
    parseRebaselineStatus(
      { ...staged, progress: { ...staged.progress, verifiedBytes: 1048576 } },
      'kilo'
    ),
    null
  );
  assert.equal(
    parseRebaselineStatus(
      { ...staged, committed: { ...committed, recipientEnvelope: 'private' } },
      'kilo'
    ),
    null
  );
});
test('only fresh exact source and validator counterpart creates a single owner action, default off and read-only fail closed', () => {
  assert.equal(rebaselinePeer(source, [source, peer]), peer);
  assert.equal(rebaselineApprovalRequired(source, [source, peer], infra, true, now, now), true);
  assert.deepEqual(
    devicePendingApprovals(source, infra, true, now, now, undefined, undefined, undefined, [
      source,
      peer
    ]),
    ['rebaseline']
  );
  assert.deepEqual(
    devicePendingApprovals(peer, infra, true, now, now, undefined, undefined, undefined, [
      source,
      peer
    ]),
    []
  );
  for (const nodes of [
    [source],
    [source, { ...peer, revokedAt: now }],
    [source, { ...peer, rebaseline: { ...peerStatus, proposalSHA256: H('9') } }],
    [source, { ...peer, rebaseline: { ...peerStatus, status: 'approved' as const } }]
  ]) {
    assert.equal(rebaselineApprovalRequired(source, nodes, infra, true, now, now), false);
  }
  assert.equal(
    rebaselineApprovalRequired(
      source,
      [source, peer],
      { ...infra, rebaselineOwnerSetup: false },
      true,
      now,
      now
    ),
    false
  );
  assert.equal(
    rebaselineApprovalRequired(
      source,
      [source, peer],
      { ...infra, ownerPolicyStepUp: false },
      true,
      now,
      now
    ),
    false
  );
  assert.equal(rebaselineApprovalRequired(source, [source, peer], infra, false, now, now), false);
  assert.equal(
    rebaselineApprovalRequired(source, [source, peer], infra, true, now, now - 600_000),
    false
  );
  assert.equal(
    rebaselineApprovalRequired(
      source,
      [source, peer],
      infra,
      true,
      summary.expiresAt * 1000,
      summary.expiresAt * 1000
    ),
    false
  );
});
test('authenticated /v1/nodes copies only exact validated rebaseline fields and explicit feature flag', async () => {
  const raw = {
    nodes: [
      { ...source, rebaseline: summary },
      { ...peer, rebaseline: { ...summary, role: 'validator' } }
    ],
    mode: 'manage',
    infrastructure: infra
  };
  const res = await loadOwnerOverview({
    includeAudit: false,
    request: async () => Response.json(raw)
  });
  assert.equal(res.infrastructure?.rebaselineOwnerSetup, true);
  assert.deepEqual(res.nodes[0].rebaseline, parsed);
  assert.deepEqual(res.nodes[1].rebaseline, peerStatus);
  const invalid = await loadOwnerOverview({
    includeAudit: false,
    request: async () =>
      Response.json({ ...raw, nodes: [{ ...source, rebaseline: { ...summary, secret: 'no' } }] })
  });
  assert.equal(invalid.nodes[0].rebaseline, undefined);
});


test("owner diagnostic copies only an allowlisted stage and never offers approval",async()=>{
 const raw={nodes:[{...source,rebaseline:undefined,rebaselineBlockedStage:"readiness-validator",
     rebaselineLastSourceStage:"workspace-replica"},
   {...peer,rebaseline:undefined,rebaselineBlockedStage:"raw private identifier",rebaselineLastSourceStage:"prior-exact"}],mode:"manage",infrastructure:infra};
 const res=await loadOwnerOverview({includeAudit:false,request:async()=>Response.json(raw)});
 assert.equal(res.nodes[0].rebaselineBlockedStage,"readiness-validator");
 assert.equal(res.nodes[0].rebaselineLastSourceStage,"workspace-replica");
 assert.equal(res.nodes[0].rebaseline,undefined);
 assert.equal(res.nodes[1].rebaselineBlockedStage,undefined);
 assert.equal(res.nodes[1].rebaselineLastSourceStage,undefined);
 assert.equal(rebaselineApprovalRequired(res.nodes[0],res.nodes,infra,true,Date.now(),Date.now()),false);
 const invalid=await loadOwnerOverview({includeAudit:false,request:async()=>Response.json({
   ...raw,nodes:[{...raw.nodes[0],rebaselineLastSourceStage:"raw private identifier"},raw.nodes[1]]})});
 assert.equal(invalid.nodes[0].rebaselineLastSourceStage,undefined);
});

test("granular historical root diagnostics remain owner-safe fixed labels without approval",async()=>{
 const stages=["old-root-row","old-root-head","old-root-receipt","old-root-envelope",
   "old-root-mirror",...envelopeReplicaStages,"old-root-live","old-root-recheck"] as const;
 const labels=new Set<string>();
 for(const stage of stages){
   const response=await loadOwnerOverview({includeAudit:false,request:async()=>Response.json({
     nodes:[{...source,rebaseline:undefined,rebaselineBlockedStage:stage,rebaselineLastSourceStage:stage}],
     mode:"manage",infrastructure:infra
   })});
   assert.equal(response.nodes[0].rebaselineBlockedStage,stage);
   assert.equal(response.nodes[0].rebaselineLastSourceStage,undefined);
   assert.equal(rebaselineApprovalRequired(response.nodes[0],response.nodes,infra,true,Date.now(),Date.now()),false);
   const separate=await loadOwnerOverview({includeAudit:false,request:async()=>Response.json({
     nodes:[{...source,rebaseline:undefined,rebaselineBlockedStage:"readiness-graph",rebaselineLastSourceStage:stage}],
     mode:"manage",infrastructure:infra
   })});
   assert.equal(separate.nodes[0].rebaselineBlockedStage,"readiness-graph");
   assert.equal(separate.nodes[0].rebaselineLastSourceStage,stage);
   assert.equal(rebaselineApprovalRequired(separate.nodes[0],separate.nodes,infra,true,Date.now(),Date.now()),false);
   labels.add(rebaselineBlockedLabel(stage));
 }
 assert.equal(labels.size,stages.length);
});
