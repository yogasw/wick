import assert from 'node:assert/strict';
import {test} from 'node:test';
import {BACKUP_V2_REQUEST_TTL_MS,backupV2RequestLine,deviceBackupSummary,deviceHasBackupSupport,formatBytes,latestUsage,parseBackupV2Status,restoreTestLabel,tableTotals,tablesLine} from '../src/backup-v2-view.ts';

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

test('undelivered request expires after 10 minutes; a device without Backup says update Wick',()=>{
  const when=(ms:number)=>'t'+ms, req={device:'node-a',id:'r1',intent:'backup_v2_status',requestedAt:1000,deliveredAt:null,completedAt:null};
  const old=parseBackupV2Status({configured:true,devices:[],twoWay:[],requests:[req],reports:[]});
  assert.equal(backupV2RequestLine(old,'node-a',when,1000+BACKUP_V2_REQUEST_TTL_MS)?.pending,true);
  assert.equal(deviceHasBackupSupport(old,'node-a'),false);
  const unsupported=backupV2RequestLine(old,'node-a',when,1001+BACKUP_V2_REQUEST_TTL_MS,'0.1.600')!;
  assert.equal(unsupported.pending,false); assert.equal(unsupported.failed,true);
  assert.equal(unsupported.text,"Backup not supported on this device's version (0.1.600) — update Wick");
  const capable=parseBackupV2Status({configured:true,devices:[],twoWay:[{device:'node-a',head:'',commits:0,lastCommitAt:null,usage:[]}],requests:[req],reports:[]});
  const expired=backupV2RequestLine(capable,'node-a',when,1001+BACKUP_V2_REQUEST_TTL_MS,'0.1.700')!;
  assert.match(expired.text,/^Status check expired · the device did not pick it up within 10 minutes \(requested t1000\)/);
  // Delivered requests never expire in the view: the device is working on it.
  const delivered=parseBackupV2Status({configured:true,devices:[],twoWay:[],requests:[{...req,deliveredAt:2000}],reports:[]});
  assert.equal(backupV2RequestLine(delivered,'node-a',when,10*BACKUP_V2_REQUEST_TTL_MS)?.pending,true);
});

test('tables line shows rows and hides unknown bytes',()=>{
  const t=(name:string,rows:number,bytes:number,included:boolean)=>({name,rows,bytes,included});
  assert.equal(tablesLine([t('a',10,-1,true),t('b',1200,-1,true),t('c',-1,-1,false)]),'2 included · 1,210 rows · 1 excluded');
  assert.equal(tablesLine([t('a',3,4096,true),t('b',1,1024,false)]),'1 included · 3 rows · 4.0 KB · 1 excluded (1.0 KB)');
  assert.equal(tablesLine([]),'Not reported');
});

test('home summary per device: last backup, failure after it, two-way head',()=>{
  const view=parseBackupV2Status({configured:true,devices:[{device:'node-a',latest:{key:'k/x.wbk',sha256:SHA,size:2048,verifiedAt:10,verified:true}}],
    twoWay:[{device:'node-a',head:'e'.repeat(64),commits:4,lastCommitAt:12,usage:[]}],
    reports:[{device:'node-a',state:'failed',reason:'backup_v2_upload_failed',reportedAt:20}]});
  const s=deviceBackupSummary(view,'node-a');
  assert.deepEqual(s.backup,{at:10,size:2048,verified:true});
  assert.equal(s.failed,true); assert.equal(s.failure,'backup_v2_upload_failed');
  assert.deepEqual(s.twoWay,{head:'e'.repeat(12),commits:4,lastCommitAt:12});
  assert.deepEqual(deviceBackupSummary(view,'node-b'),{backup:null,failed:false,failure:null,twoWay:null});
});
