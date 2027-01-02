import assert from 'node:assert/strict';
import {test} from 'node:test';
import {backupV2RequestLine,formatBytes,latestUsage,legacySyncCollapsed,parseBackupV2Status,restoreTestLabel,tableTotals} from '../src/backup-v2-view.ts';

const SHA='c'.repeat(64);
test('parses the Gate backup v2 status and derives card fields',()=>{
  const view=parseBackupV2Status({configured:true,devices:[{device:'node-a',latest:{key:`backups/node-a/2027-01-02/102030-${SHA}.wbk`,sha256:SHA,size:2048,verifiedAt:1,verified:true},
    summary:{plainSize:8192,nextRunAt:5,restoreTest:'local_ok',tables:[{name:'connectors',rows:3,bytes:4096,included:true},{name:'job_runs',rows:-1,bytes:1024,included:false,reason:'excluded'}]},history:[]}]});
  assert.ok(view);
  const d=view.devices[0]!;
  assert.equal(d.file,`102030-${SHA}.wbk`);
  assert.deepEqual(tableTotals(d.tables),{included:1,excluded:1,includedBytes:4096,excludedBytes:1024});
  assert.equal(restoreTestLabel(d.restoreTest).startsWith('Passed'),true);
  assert.equal(formatBytes(2048),'2.0 KB');
  assert.equal(formatBytes(-1),'unknown');
});
test('not configured and malformed responses',()=>{
  assert.deepEqual(parseBackupV2Status({configured:false,missing:['R2_ACCOUNT_ID'],devices:[]}),{configured:false,missing:['R2_ACCOUNT_ID'],reason:null,devices:[],twoWay:[],requests:[],reports:[]});
  assert.equal(parseBackupV2Status({configured:true,devices:[{device:'x',latest:{key:'k',sha256:'bad',size:1,verifiedAt:1}}]}),null);
  assert.equal(parseBackupV2Status([]),null);
  assert.equal(restoreTestLabel(null),'Not run');
});
test('two-way data usage per device',()=>{
  const view=parseBackupV2Status({configured:true,devices:[],twoWay:[{device:'phone-1',head:'d'.repeat(64),commits:3,lastCommitAt:5,usage:[{day:'2027-01-01',up:1,down:2},{day:'2027-01-02',up:1024,down:2048}]}]});
  assert.equal(view?.twoWay[0]?.commits,3);
  assert.deepEqual(latestUsage(view!.twoWay[0]!),{day:'2027-01-02',up:1024,down:2048,total:3072});
});

test('legacy cards collapse when the node reports the old loop off, or backup v2 is verified and the loop is not running',()=>{
  assert.equal(legacySyncCollapsed({physicalDelta:'syncing',legacySync:'off'},null),true);
  assert.equal(legacySyncCollapsed({physicalDelta:'off',legacySync:'on'},{verified:true}),false);
  assert.equal(legacySyncCollapsed({physicalDelta:'off'},{verified:true}),true);
  assert.equal(legacySyncCollapsed(undefined,{verified:true}),true);
  assert.equal(legacySyncCollapsed({physicalDelta:'paused'},{verified:true}),false);
  assert.equal(legacySyncCollapsed({physicalDelta:'off'},null),false);
});

test('backup v2 owner request line: pending request, verified report, raw error',()=>{
  const base={configured:true,devices:[],twoWay:[]};
  const when=(ms:number)=>'t'+ms;
  const pending=parseBackupV2Status({...base,requests:[{device:'node-a',id:'r1',intent:'backup_v2_run',requestedAt:5,deliveredAt:null,completedAt:null}],reports:[]});
  assert.equal(backupV2RequestLine(pending,'node-a',when)?.pending,true);
  const ok=parseBackupV2Status({...base,requests:[{device:'node-a',id:'r1',intent:'backup_v2_run',requestedAt:5,deliveredAt:6,completedAt:9}],
    reports:[{device:'node-a',requestId:'r1',state:'verified',verified:true,size:2048,lastSuccessAt:8,reportedAt:9},{device:'bad'}]});
  assert.equal(ok?.reports.length,1);
  assert.match(backupV2RequestLine(ok,'node-a',when)!.text,/Verified · 2.0 KB · t8/);
  const bad=parseBackupV2Status({...base,reports:[{device:'node-a',state:'failed',reason:'backup_v2_presign_failed',detail:'raw text',reportedAt:9}]});
  const line=backupV2RequestLine(bad,'node-a',when)!;
  assert.equal(line.failed,true); assert.equal(line.detail,'raw text');
  assert.equal(backupV2RequestLine(bad,'node-b',when),null);
});
