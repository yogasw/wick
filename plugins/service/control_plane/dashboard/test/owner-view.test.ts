import assert from 'node:assert/strict';
import { test } from 'node:test';
import { relativeTime, nodeHealth, summarizeNodes, mappingRecordSummary, joinNextAction, joinRecipientTarget, deviceConnectivity, deviceMatchLabel, deviceSyncLabel, devicePhysicalDeltaLabel, deviceRestoreObservation, deviceMatchBlocker, deviceJoinLabel, devicePendingApprovals, deviceRuntimeSetupRequired, deviceJoinStatusRetry, restoreEvidenceExplanation, deviceJoinEvidenceObservation, pendingRevocationRows } from '../src/owner-view.ts';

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

test('join action follows R2 recovery then exact mapping then automatic match',()=>{
  const base={role:'recipient',state:'awaiting-artifact',mapping:{source:'awaiting-owner',recipient:'awaiting-owner'},r2Restore:'not-started'};
  assert.equal(joinNextAction(base,true,true),'restore');
  assert.equal(joinNextAction({...base,r2Restore:'awaiting-envelope'},true,true),'wait-r2');
  assert.equal(joinNextAction({...base,r2Restore:'workspace-recovery-pending'},true,true),'workspace-deposit');
  assert.equal(joinNextAction({...base,r2Restore:'restore-evidence-unavailable'},true,true),'wait-r2');
  assert.equal(joinNextAction({...base,r2Restore:'envelope-ready'},true,true),'wait-r2');
  assert.equal(joinNextAction({...base,r2Restore:'snapshot-validated'},true,true),'mapping');
  const approved={...base,r2Restore:'snapshot-validated',mapping:{source:'approved',recipient:'approved'}};
  assert.equal(joinNextAction(approved,true,true),'verify');
  assert.equal(joinNextAction({...approved,r2Restore:'resume-required'},true,true),'restore');
  assert.equal(joinNextAction({...approved,r2Restore:'expired-or-revoked'},true,true),'verify');
  assert.equal(joinNextAction(approved,true,false),'sync');
  assert.equal(joinNextAction({...approved,match:'not-verified'},false,true),'request-match');
  assert.equal(joinNextAction({...approved,match:'not-verified',matchRecheck:{status:'pending'}},false,true),'verify');
  assert.equal(joinNextAction({...approved,match:'match'},false,true),'verify');
  assert.equal(joinNextAction({...approved,match:'different'},false,true),'request-match');
  assert.equal(joinNextAction({...approved,match:'different',matchRecheck:{status:'pending'}},false,true),'verify');
  assert.equal(joinNextAction({...approved,match:'different',matchRecheck:{status:'timeout'}},false,true),'retry-match');
  assert.equal(joinNextAction({...approved,match:'not-verified'},false,false),'sync');
  assert.equal(joinNextAction({...approved,role:'source',match:'not-verified'},false,true),'source');
  assert.equal(joinNextAction({...approved,matchRecheck:{status:'timeout'}},true,true),'retry-match');
  assert.equal(joinNextAction({...base,role:'source'},true,true),'source');
  assert.equal(joinNextAction({...base,state:'awaiting-recovery-proof',resumeAvailable:true},true,true),'wait');
  assert.equal(joinNextAction({...base,state:'resume-required',resumeAvailable:true},true,true),'resume');
  assert.equal(joinNextAction({...base,state:'expired',resumeAvailable:true},true,true),'resume');
  assert.equal(joinNextAction({...base,state:'expired',resumeAvailable:false},true,true),'wait');
  assert.equal(joinNextAction({...base,r2Restore:undefined},true,true),'mapping');
  assert.equal(joinNextAction({...base,mapping:{source:'waiting-catalog',recipient:'awaiting-owner'},r2Restore:'snapshot-validated'},true,true),'mapping');
});

test('source card points to the exact mirrored recipient join, not an arbitrary device',()=>{
  const source={id:'source',logicalJoins:[{peerId:'recipient',role:'source'}]};
  const recipient={id:'recipient',logicalJoins:[{peerId:'source',role:'recipient'}]};
  assert.equal(joinRecipientTarget('source','recipient',[source,recipient]),'join:recipient:source');
  assert.equal(joinRecipientTarget('source','recipient',[source]),null);
  assert.equal(joinRecipientTarget('source','recipient',[source,{...recipient,logicalJoins:[{peerId:'other',role:'recipient'}]}]),null);
});

test('device connectivity distinguishes current, stale, absent, offline and stale registry evidence', () => {
  assert.equal(deviceConnectivity(node({lastSeen: now - 2_000, heartbeatStatus:'current'}), now, now), 'online');
  assert.equal(deviceConnectivity(node({lastSeen: now - 360_000, heartbeatStatus:'stale'}), now, now), 'stale');
  assert.equal(deviceConnectivity(node({lastSeen: now - 86_400_001}), now, now), 'offline');
  assert.equal(deviceConnectivity(node({}), now, now), 'unknown');
  assert.equal(deviceConnectivity(node({lastSeen: now - 2_000}), now, now - 600_000), 'unknown');
  assert.equal(deviceConnectivity(node({lastSeen: now - 600_000, heartbeatStatus:'current'}), now, now), 'unknown');
  assert.equal(deviceConnectivity(node({lastSeen: now - 600_000, heartbeatStatus:'current',heartbeatStaleAfterMs:1_200_000}),now,now),'online');
  assert.equal(deviceConnectivity(node({lastSeen: now - 1_200_001,heartbeatStatus:'stale',heartbeatStaleAfterMs:1_200_000}),now,now),'stale');
  assert.equal(deviceConnectivity(node({lastSeen: now - 600_000,heartbeatStatus:'current',heartbeatStaleAfterMs:1_200_000}),now,now-600_000),'unknown');
  assert.equal(deviceConnectivity(node({lastSeen: now + 90_000}), now, now), 'unknown');
  assert.equal(deviceConnectivity(node({lastSeen: now, revokedAt: now}), now, now), 'revoked');
});

test('compact sync and match status never confuse unavailable and unverified data', () => {
  assert.equal(deviceSyncLabel(node({})), 'Not reported');
  assert.equal(deviceSyncLabel(node({syncNow:{status:'published'}})), 'Changes published');
  assert.equal(deviceMatchLabel(node({})), 'No Join');
  assert.equal(deviceMatchLabel(node({logicalJoins:[{match:'match'}, {match:'not-verified'}]})), 'Not verified');
  assert.equal(deviceMatchLabel(node({logicalJoins:[{match:'different'}, {match:'match'}]})), 'Conflict');
  assert.equal(deviceMatchLabel(node({logicalJoins:[{match:'matching'}]})), 'Verifying');
  assert.equal(deviceMatchLabel(node({logicalJoins:[{match:'match'}]})), 'Matched');
});

test('device action badge only reflects current independently confirmed owner approvals',()=>{
 const infra={workspaceRecoveryDeposit:true,physicalOwnerSetup:true,kmsRegistration:true,logicalMappingSetup:true,r2JoinRestore:true};
 const recipient={role:'recipient',state:'awaiting-artifact',r2Restore:'not-started'};
 const status=(status:string,checkedAt=now)=>({status,checkedAt});
 const pending={pending:2,checkedAt:now};
 const all=(n=node({logicalJoins:[recipient]}),canWrite=true,checkedAt=now)=>devicePendingApprovals(n,infra,canWrite,now,checkedAt,status('ready'),status('awaiting-owner'),pending);
 assert.deepEqual(all(),['recovery','physical','join','rkms']);
 assert.deepEqual(all(node({revokedAt:now,logicalJoins:[recipient]})),[]);
 assert.deepEqual(all(undefined,false),[]);
 assert.deepEqual(all(undefined,true,now-600_000),[]);
 const wait=node({syncNow:{status:'unavailable'},logicalJoins:[{...recipient,r2Restore:'awaiting-envelope'}]});
 assert.deepEqual(devicePendingApprovals(wait,infra,true,now,now,status('awaiting-replica'),status('prepared'),{pending:0,checkedAt:now}),[]);
 assert.deepEqual(devicePendingApprovals(wait,infra,true,now,now,status('ready',now-600_000),status('awaiting-owner',now-600_000),{pending:2,checkedAt:now-600_000}),[]);
 for(const s of ['unavailable','not-configured','approved','scope-conflict','pending',null]){
  assert.deepEqual(devicePendingApprovals(wait,infra,true,now,now,status('original-not-mirrored'),status(s),undefined),[]);
 }
 assert.deepEqual(devicePendingApprovals(node({logicalJoins:[{...recipient,role:'source'}]}),infra,true,now,now),[]);
 assert.deepEqual(devicePendingApprovals(node({logicalJoins:[{...recipient,r2Restore:'snapshot-validated',mapping:{source:'awaiting-owner',recipient:'approved'}}]}),infra,true,now,now),['join']);
});

test('physical delta summary never uses the legacy manual sync flag or claims policy approval is a receipt',()=>{
  const n=node({syncNow:{status:'unavailable'}});
  const status=(status:string|null,checkedAt=now)=>({status,checkedAt});
  assert.equal(devicePhysicalDeltaLabel(n,true,undefined,now,true),'Checking setup');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('not-configured'),now,true),'Setup required');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('awaiting-owner'),now,true),'Approval required');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('prepared'),now,true),'Installing policy');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('approved'),now,true),'Policy approved · sync unverified');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('approved',now-600_000),now,true),'Status stale');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('unavailable'),now,true),'Setup status unavailable');
  assert.equal(devicePhysicalDeltaLabel(n,false,status('approved'),now,true),'Not enabled');
  assert.equal(devicePhysicalDeltaLabel(n,true,status('approved'),now,false),'Status unknown');
  assert.equal(devicePhysicalDeltaLabel(node({revokedAt:now}),true,status('approved'),now,true),'Revoked');
});

test('compact Join distinguishes each restore prerequisite without inventing a data match',()=>{
  const n=(r2Restore:string)=>node({logicalJoins:[{state:'awaiting-artifact',match:'not-verified',r2Restore}]});
  assert.equal(deviceJoinLabel(n('awaiting-envelope')),'Preparing recovery envelope');
  assert.equal(deviceJoinLabel(n('envelope-ready')),'Waiting for node restore');
  assert.equal(deviceJoinLabel(n('restore-evidence-unavailable')),'Restore evidence unavailable');
  assert.equal(deviceJoinLabel(n('workspace-recovery-pending')),'Recovery deposit required');
  assert.equal(deviceJoinLabel({logicalJoins:[{state:'status-unavailable'}]} as any),'Join status unavailable');
  assert.equal(deviceJoinLabel(n('resume-required')),'Restore approval required');
  assert.equal(deviceMatchLabel(n('envelope-ready')),'Not verified');
  assert.equal(deviceMatchBlocker(n('envelope-ready')),'Waiting for R2 validation');
  const verified=n('snapshot-validated');
  assert.equal(deviceMatchBlocker({...verified,logicalJoins:[{...verified.logicalJoins[0],mapping:{source:'approved',recipient:'approved'}}]}),'Waiting for signed match evidence');
});

test('fresh node observations distinguish disabled runtime, scratch and sync without claiming Match',()=>{
  const nativeRuntime={physicalDelta:'off',r2Restore:'waiting-scratch',logicalSync:'off',observedAt:now};
  const n=node({nativeRuntime,logicalJoins:[{state:'awaiting-artifact',match:'not-verified',r2Restore:'envelope-ready'}]});
  const e={status:'approved',checkedAt:now};
  assert.equal(devicePhysicalDeltaLabel(n,true,e,now,true),'Runtime disabled');
  assert.equal(deviceRestoreObservation(n,now,true),'Protected memory scratch required');
  assert.equal(deviceMatchLabel(n),'Not verified');
  assert.equal(deviceRestoreObservation(n,now+360000,true),null);
  assert.equal(devicePhysicalDeltaLabel(n,true,e,now+360000,true),'Status stale');
  const r=node({nativeRuntime:{...nativeRuntime,physicalDelta:'receipt-verified',r2Restore:'snapshot-validated'},logicalJoins:[{state:'awaiting-artifact',match:'not-verified'}]});
  assert.equal(devicePhysicalDeltaLabel(r,true,e,now,true),'Node reports successful sync check');
  const cycle=node({nativeRuntime:{...nativeRuntime,physicalDelta:'cycle-verified'}});
  assert.equal(devicePhysicalDeltaLabel(cycle,true,e,now,true),'Node reports successful sync check');
  const source = {...r, logicalJoins: [{...r.logicalJoins[0], role: 'source'}]};
  assert.equal(deviceRestoreObservation(source,now,true),null);
  assert.equal(deviceRestoreObservation(r,now,true),'Node reports snapshot validated');
  assert.equal(deviceMatchLabel(r),'Not verified');
});

test('next actions distinguish source runtime setup from recipient restore and unknown status',()=>{
  const base={lastSeen:now-1000,nativeRuntime:{physicalDelta:'off',r2Restore:'off',logicalSync:'off',observedAt:now-1000}};
  const source=node({...base,logicalJoins:[{role:'source',state:'status-unavailable'}]});
  const recipient=node({...base,logicalJoins:[{role:'recipient',state:'status-unavailable'}]});
  assert.equal(deviceRuntimeSetupRequired(source,true,now,true),true);
  assert.equal(deviceRuntimeSetupRequired(recipient,true,now,true),false);
  assert.equal(deviceRuntimeSetupRequired(source,false,now,true),false);
  assert.equal(deviceRuntimeSetupRequired(source,true,now+600000,true),false);
  assert.equal(deviceRuntimeSetupRequired(source,true,now,false),false);
  assert.equal(deviceRuntimeSetupRequired({...source,revokedAt:now},true,now,true),false);
  assert.equal(deviceJoinStatusRetry(recipient,now,now-1000),true);
  assert.equal(deviceJoinStatusRetry(recipient,now,now-600000),false);
  assert.equal(deviceJoinStatusRetry({...recipient,revokedAt:now},now,now),false);
  assert.equal(deviceJoinStatusRetry(node({...base,logicalJoins:[{role:'recipient',state:'awaiting-artifact',r2Restore:'not-started'}]}),now,now),false);
});

test('exact restore diagnostics explain the blocker and restrict manual retry',()=>{
 const restore=(r2RestoreReason)=>node({lastSeen:now,logicalJoins:[{role:'recipient',state:'awaiting-artifact',r2Restore:'restore-evidence-unavailable',r2RestoreReason}]});
 assert.equal(restoreEvidenceExplanation('source-evidence-timeout'),'Backup evidence check timed out.');
 assert.equal(restoreEvidenceExplanation('source-evidence-mismatch'),'The source backup no longer matches this Join.');
 assert.equal(restoreEvidenceExplanation('restore-intent-invalid'),'The recovery scope does not pass validation.');
 assert.equal(deviceJoinEvidenceObservation(restore('source-evidence-timeout')),'Backup evidence check timed out.');
 assert.equal(restoreEvidenceExplanation('restore-status-timeout','recorded-expired'),'Restore authority timed out. Expired permit recorded.');
 assert.equal(restoreEvidenceExplanation('restore-status-timeout','recorded-unexpired'),'Restore authority timed out. Permit recorded; validity unchecked.');
 assert.equal(deviceJoinEvidenceObservation(restore(undefined)),null);
 assert.equal(deviceJoinEvidenceObservation(node({logicalJoins:[{state:'awaiting-artifact',r2Restore:'not-started',r2RestoreReason:'source-evidence-timeout'}]})),null);
 assert.equal(deviceJoinStatusRetry(restore('source-evidence-timeout'),now,now),true);
 assert.equal(deviceJoinStatusRetry(restore('restore-status-unavailable'),now,now),true);
 assert.equal(deviceJoinStatusRetry(restore('source-evidence-mismatch'),now,now),false);
 assert.equal(deviceJoinStatusRetry(restore('restore-intent-invalid'),now,now),false);
});

test('longer presence window never lengthens protected runtime evidence freshness',()=>{
  const n=node({lastSeen:now-600_000,heartbeatStatus:'current',heartbeatStaleAfterMs:1_200_000,
    nativeRuntime:{physicalDelta:'cycle-verified',r2Restore:'waiting-scratch',logicalSync:'off',observedAt:now-600_000}})
  assert.equal(deviceConnectivity(n,now,now),'online')
  assert.equal(devicePhysicalDeltaLabel(n,true,{proposal:null,status:'approved',checkedAt:now},now,true),'Policy approved · sync unverified')
})

test('pending revocation rows show short id, waiting targets, attempts, retry and last error', () => {
  const rows = pendingRevocationRows([
    { node: 'abcdefghijklmnopqrst', targets: ['kms'], attempt: 7, due: now + 60_000, lastAttemptAt: now, lastErrors: [{ target: 'kms', code: 'kms_unavailable' }] },
    { node: 'short-id', targets: ['kms'], attempt: 0, due: now, lastAttemptAt: null, lastErrors: [] },
  ]);
  assert.deepEqual(rows[0], { node: 'abcdefghijklmnopqrst', shortNode: 'abcdefghijkl…', targets: 'kms', attempts: 7, due: now + 60_000, lastAttemptAt: now, lastError: 'kms:kms_unavailable' });
  assert.equal(rows[1].shortNode, 'short-id');
  assert.equal(rows[1].lastError, 'none');
});
