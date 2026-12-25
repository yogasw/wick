import assert from 'node:assert/strict';
import { test } from 'node:test';
import { relativeTime, nodeHealth, summarizeNodes, mappingRecordSummary, joinNextAction, joinRecipientTarget, deviceConnectivity, deviceMatchLabel, deviceSyncLabel } from '../src/owner-view.ts';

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
