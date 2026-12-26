import test from 'node:test';
import assert from 'node:assert/strict';
import {generateKeyPairSync,sign} from 'node:crypto';
import {createJoinSourcePolicy} from './join-source-policy.ts';
const t=1700000000000,origin='https://gate.example.test',team='https://team.cloudflareaccess.com',owner='test-owner';
const graph='a'.repeat(64),workspace='lab',sourceNode='source',dataset='all',strategy='logical-merge' as const;
const evidence={workspace,sourceNode,dataset,graphId:graph,manifestDigest:'b'.repeat(64),receiptDigest:'c'.repeat(64),generation:1,keyEpoch:1,recoveryFingerprint:'d'.repeat(64),policyEpoch:1};
const intent={workspace,sourceNode,dataset,strategy,graphId:graph,ticketHash:'A'.repeat(43),expiresAt:t+300000};
test('real Access signature and exact live retained evidence, logical only',async()=>{
 const keys=generateKeyPairSync('rsa',{modulusLength:2048}),b64=(s:string|Buffer)=>Buffer.from(s).toString('base64url');
 const jwt=(overrides={})=>{const body=b64(JSON.stringify({alg:'RS256',kid:'fixture'}))+'.'+b64(JSON.stringify({iss:team,sub:owner,email:'owner@example.test',aud:['fixture'],type:'app',iat:t/1000,exp:t/1000+300,...overrides}));return body+'.'+b64(sign('RSA-SHA256',Buffer.from(body),keys.privateKey));};
 let live=true,recheck=false,returned={...evidence},calls=0,now=t;
 const env:any={WORKSPACE_ID:workspace,JOIN_GRAPH_ID:graph,JOIN_SOURCE_POLICY_ENABLED:'true',DASHBOARD_ORIGIN:origin,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:'fixture',ACCESS_OWNER_SUB:owner,JOIN_SOURCE_BASELINE_EVIDENCE:{async evidence(w:string,n:string,d:string,g:string){assert.deepEqual([w,n,d,g],[workspace,sourceNode,dataset,graph]);calls++;if(recheck)live=false;return returned;}},SYNC_NODE_IDENTITY:{async isProofRegisteredAndNotRevoked(){return live;}}};
 const p=createJoinSourcePolicy(env,{now:()=>now,fetchKeys:async()=>[{...keys.publicKey.export({format:'jwk'}),kid:'fixture'}]});
 assert.equal(await p.strategyReady('empty-bootstrap'),false);assert.equal(await p.strategyReady(strategy),true);
 assert.equal(await p.verifyOwner(intent,{jwt:jwt(),origin}),true);
 env.JOIN_PASSKEY_REQUIRED='true';
 assert.equal(await p.verifyOwner(intent,{jwt:jwt(),origin}),false);
 let used=0; const stale={jwt:jwt({iat:t/1000-120}),origin,joinPasskey:{label:'Fresh Wick',nonce:'A'.repeat(43),assertion:{fixture:true}}};
 env.JOIN_INVITATION_AUTHORIZATION={async consume(i,p){assert.deepEqual(i,intent);assert.deepEqual(p,stale);return ++used===1}};
 assert.equal(await p.verifyOwner(intent,stale),true);
 assert.equal(await p.verifyOwner(intent,stale),false);
 assert.equal(await p.verifyOwner(intent,{jwt:jwt(),origin}),false);
 delete env.JOIN_PASSKEY_REQUIRED;
 for(const [i,proof] of [[{...intent,workspace:'other'},{jwt:jwt(),origin}],[intent,{jwt:jwt({sub:'other'}),origin}],[intent,{jwt:jwt({aud:['other']}),origin}],[intent,{jwt:jwt({iat:t/1000-60}),origin}],[intent,{jwt:jwt(),origin:'https://other.example.test'}]] as const)assert.equal(await p.verifyOwner(i,proof),false);
 const result=await p.verifiedSource(intent);assert.deepEqual(result,{manifestDigest:evidence.manifestDigest,receiptDigest:evidence.receiptDigest,generation:1,keyEpoch:1});
 assert.equal(Object.hasOwn(result!,'recoveryFingerprint'),false);
 const before=calls;assert.equal(await p.verifiedSource({...intent,graphId:'f'.repeat(64)}),null);assert.equal(calls,before);
 assert.equal(await p.verifiedSource(intent,{...result!,generation:2}),null);
 returned={...returned,receiptDigest:'f'.repeat(64)};assert.equal(await p.verifiedSource(intent,result!),null);
 returned={...evidence};recheck=true;assert.equal(await p.verifiedSource(intent,result!),null);recheck=false;live=true;
 now=t+400000;assert.equal(await p.verifiedSource(intent),null);
 assert.deepEqual(await p.verifiedSource(intent,result!),{...result,restoreEvidence:evidence});
 const workspaceEvidence={...evidence,workspaceRecoveryFingerprint:'e'.repeat(64),workspaceRecoveryEnvelopeSHA256:'f'.repeat(64),workspaceRecoveryKeyId:'rkms:lab'};
 returned=workspaceEvidence;
 assert.deepEqual(await p.verifiedSource(intent,result!),{...result,restoreEvidence:workspaceEvidence});
 for(const malformed of [{...workspaceEvidence,workspaceRecoveryEnvelopeSHA256:undefined},{...workspaceEvidence,workspaceRecoveryFingerprint:evidence.recoveryFingerprint},{...workspaceEvidence,workspaceRecoveryKeyId:'bad / key'},{...workspaceEvidence,extra:'private'}]){
  returned=malformed;
  assert.deepEqual(await p.verifiedSource(intent,result!),{...result,restoreEvidence:null});
 }
 const active={...workspaceEvidence,keyEpoch:2,policyEpoch:2,manifestDigest:"1".repeat(64),receiptDigest:
     "2".repeat(64),workspaceRecoveryKeyId:"rb-data-"+"3".repeat(64)};
 returned=active;
   now=t;
 const activePin={workspace,sourceNode,graphId:graph,manifestDigest:active.manifestDigest,receiptDigest:
     active.receiptDigest,keyId:active.workspaceRecoveryKeyId,keyEpoch:2,policyEpoch:2,recoveryFingerprint:
     active.recoveryFingerprint,schemaDigest:"4".repeat(64),workspaceRecoveryFingerprint:
     active.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:active.workspaceRecoveryEnvelopeSHA256};
 assert.equal(await p.verifiedSource(intent),null,"new current key cannot issue without independent finalized pin");
 env.REBASELINE_OWNER_APPROVAL_ENABLED="true";
   let finalized:any=null;
 env.OWNER_POLICY_STEPUP_STATE={getByName:w=>({activeRebaselineJoinPin:async i=>{assert.equal(w,workspace);
         assert.equal(i.workspaceRecoveryKeyId,active.workspaceRecoveryKeyId);
         return finalized;
         }})};
 assert.equal(await p.verifiedSource(intent),null);
   finalized={...activePin,keyId:"caller"};
 assert.equal(await p.verifiedSource(intent),null);
   finalized=activePin;
 assert.deepEqual(await p.verifiedSource(intent),{manifestDigest:active.manifestDigest,receiptDigest:
     active.receiptDigest,generation:1,keyEpoch:2});
 assert.equal(await p.verifiedSource(intent,result!),null,"fresh old-root invitation cannot use current active pin");
 returned=evidence;
 env.JOIN_SOURCE_POLICY_ENABLED='false';assert.equal(await p.strategyReady(strategy),false);assert.equal(await p.verifiedSource(intent,result!),null);
});
