import assert from 'node:assert/strict';
import {test} from 'node:test';
import {formatBytes,parseBackupV2Status,restoreTestLabel,tableTotals} from '../src/backup-v2-view.ts';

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
  assert.deepEqual(parseBackupV2Status({configured:false,missing:['R2_ACCOUNT_ID'],devices:[]}),{configured:false,missing:['R2_ACCOUNT_ID'],reason:null,devices:[]});
  assert.equal(parseBackupV2Status({configured:true,devices:[{device:'x',latest:{key:'k',sha256:'bad',size:1,verifiedAt:1}}]}),null);
  assert.equal(parseBackupV2Status([]),null);
  assert.equal(restoreTestLabel(null),'Not run');
});
