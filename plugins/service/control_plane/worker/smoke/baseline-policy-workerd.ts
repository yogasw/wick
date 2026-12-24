// Synthetic Workerd RPC reentrancy test. The legacy passkey and authority
// providers are mocked here; real ES256 and owner JWT tests are separate.
import assert from 'node:assert/strict';
import {generateKeyPairSync,sign,createHash,verify,createPublicKey} from 'node:crypto';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import {mkdtemp,mkdir,rm,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {writeModule} from '../../tools/worker-module.ts';
const cwd=await mkdtemp(join(tmpdir(),'wick-baseline-policy-'));
const q=JSON.stringify,origin='https://gate.example.test',team='https://fixture.cloudflareaccess.com',workspace='lab',owner='owner-fixture',email='owner@example.test',node='node',graph='a'.repeat(64),recovery='b'.repeat(64),receipt=Buffer.alloc(32,3).toString('base64url');
const access=generateKeyPairSync('rsa',{modulusLength:2048}),key=generateKeyPairSync('ec',{namedCurve:'prime256v1'}),jwk=key.privateKey.export({format:'jwk'});
const priv={kty:jwk.kty,crv:jwk.crv,x:jwk.x,y:jwk.y,d:jwk.d},ownerFP=createHash('sha256').update(q({crv:jwk.crv,kty:jwk.kty,x:jwk.x,y:jwk.y})).digest('base64url');
const now=Math.floor(Date.now()/1000),trust={format:'wick-control-plane-baseline-trust-v1',workspace,node_id:node,owner_fingerprint:ownerFP,graph_id:graph,receipt_fingerprint:receipt,receipt_public_path:'/state/receipt.der',recovery_fingerprint:recovery,recovery_private_path:'/offline/recover',issued_at:now-1,expires_at:now+800,request_interval_millis:4000};
const policy={format:'wick-control-plane-local-baseline-policy-v1',workspace,node_id:node,revision:'fixture',issued_at:now-1,expires_at:now+600,allow_backup:true,allow_restore:false,capture:{Source:'/source/wick.sqlite',Scratch:'/scratch/backup',SpoolPath:'/spool/backup',Scope:{Workspace:workspace,Sender:node,Receiver:node,SnapshotID:'first',Dataset:'all',KeyID:'key',PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:'c'.repeat(64),MaxPlainBytes:8<<20,SpoolQuotaBytes:10<<20,ScratchQuotaBytes:16<<20},wrapped_key_ref:'key-ref',recovery_fingerprint:recovery,receipt_fingerprint:receipt,transport_endpoint:'https://device.example.test/v1/chunks',restore_cipher_dir:'',recovery_target:'',graph_id:graph,remote_policy_epoch:1,envelope_sha256:'d'.repeat(64),source_device:1,source_inode:2};
const proposal={trust,policy};
const pair=()=>generateKeyPairSync('ec',{namedCurve:'prime256v1'}),joinKey=pair(),map=pair(),lr=pair(),remote=pair();
const pinDER=(k:any)=>Buffer.from(k.publicKey.export({format:'der',type:'spki'})).toString('base64url');
const sourcePins={joinPublicDER:pinDER(joinKey),ownerPublicDER:pinDER(map),receiptPublicDER:pinDER(lr),remotePublicDER:pinDER(remote)};
const decision={workspace,sourceNode:node,dataset:'all',strategy:'logical-merge',manifestDigest:'e'.repeat(64),receiptDigest:'f'.repeat(64),generation:1,keyEpoch:1,graphId:graph,ticketHash:Buffer.alloc(32,8).toString('base64url'),expiresAt:Date.now()+290000,signature:''};
decision.signature=Buffer.from(sign('sha256',Buffer.from(q(['wick-database-join-v1',decision.workspace,decision.sourceNode,decision.dataset,decision.strategy,decision.graphId,decision.ticketHash,decision.expiresAt,decision.manifestDigest,decision.receiptDigest,decision.generation,decision.keyEpoch])),{key:joinKey.privateKey,dsaEncoding:'ieee-p1363'})).toString('base64url');
const pin={node_id:node,graph_id:graph,receipt_fingerprint:receipt,recovery_fingerprint:recovery,receipt_public_path:trust.receipt_public_path,recovery_private_path:trust.recovery_private_path,transport_endpoint:policy.transport_endpoint,source_device:1,source_inode:2,source_uid:0,source:policy.capture.Source,scratch:policy.capture.Scratch,spool_path:policy.capture.SpoolPath,expected_schema:policy.capture.ExpectedSchema,key_id:'key',wrapped_key_ref:'key-ref',restore_cipher_dir:'',recovery_target:'',max_plain_bytes:8<<20,max_spool_quota_bytes:10<<20,max_scratch_quota_bytes:16<<20};
const common={WORKSPACE_ID:workspace,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:'fixture-aud',ACCESS_OWNER_SUB:owner,DASHBOARD_ORIGIN:origin};
const cred=Buffer.from('synthetic-credential').toString('base64url'),challenge=Buffer.alloc(32,4).toString('base64url'),b64=(v:Buffer|string)=>Buffer.from(v).toString('base64url');
const port=Number(process.env.WORKERD_TEST_PORT??'19880');
const text=(values:Record<string,string>)=>Object.entries(values).map(([name,value])=>`(name=${q(name)},text=${q(value)})`);
const svc=(name:string,service:string,entrypoint:string)=>`(name=${q(name)},service=(name=${q(service)},entrypoint=${q(entrypoint)}))`;
const modules=(names:string[])=>names.map(n=>`(name="${n}.mjs",esModule=embed "${n}.mjs")`).join(',');
const worker=(name:string,names:string[],bindings:string[],extra='')=>`(name=${q(name)},worker=(compatibilityDate="2026-12-17",globalOutbound="jwks",modules=[${modules(names)}],bindings=[${bindings.join(',')}]${extra}))`;
let child:any,closed:any;
try{
 await mkdir(join(cwd,'sync'));await mkdir(join(cwd,'kms'));await mkdir(join(cwd,'worker/src'),{recursive:true});await mkdir(join(cwd,'state'));
 const shared=['worker/src/auth','worker/src/store'];
 const n1=['sync/owner-policy-stepup-entrypoint','kms/approvals','sync/join-passkey-approval','sync/owner-policy-stepup','sync/owner-policy-legacy-stepup','sync/legacy-gate-passkey-policy','sync/key-envelope-registry','sync/baseline-policy-contract','sync/logical-mapping-registry','sync/logical-data-match','sync/join-r2-restore-policy','sync/logical-apply-permit','worker/src/database-join',...shared];
 const n2=['sync/baseline-policy-signer-entrypoint','sync/baseline-policy-signer','sync/baseline-policy-contract','worker/src/join-token','worker/src/database-join','worker/src/auth'];
 const n3=['worker/src/owner-policy-stepup-http','worker/src/auth','sync/baseline-policy-contract','sync/logical-mapping-registry','sync/logical-data-match','sync/join-r2-restore-policy','sync/key-envelope-registry','sync/logical-apply-permit','worker/src/database-join'];
 for(const n of new Set([...n1,...n2,...n3]))await writeModule(new URL('../../'+n+'.ts',import.meta.url),join(cwd,n+'.mjs'));
 await writeFile(join(cwd,'jwks.mjs'),`export default {fetch(){return Response.json(${q({keys:[{...access.publicKey.export({format:'jwk'}),kid:'fixture'}]})})}};`);
 await writeFile(join(cwd,'legacy.mjs'),`import{WorkerEntrypoint}from'cloudflare:workers';export class Legacy extends WorkerEntrypoint{begin(intent,nonce,proof){return proof.jwt&&intent&&nonce?{challenge:${q(challenge)},rpId:'gate.example.test',allowCredentials:[{type:'public-key',id:${q(cred)}}],userVerification:'required',timeout:45000}:null}finish(intent,nonce,proof,assertion){return !!(intent&&nonce&&proof.jwt&&assertion.credentialId===${q(cred)})}}`);
 await writeFile(join(cwd,'eligibility.mjs'),`import{WorkerEntrypoint}from'cloudflare:workers';export class Eligibility extends WorkerEntrypoint{eligible(p){return p.workspace===${q(workspace)}&&p.graphId===${q(graph)}&&p.policyEpoch===1}evidence(){return ${q({workspace,sourceNode:node,dataset:'all',graphId:graph,manifestDigest:decision.manifestDigest,receiptDigest:decision.receiptDigest,generation:1,keyEpoch:1,recoveryFingerprint:recovery,policyEpoch:1})}}}`);
 await writeFile(join(cwd,'gate.mjs'),`import{ownerPolicyStepUpHTTP}from'./worker/src/owner-policy-stepup-http.mjs';export default{async fetch(req,env){const u=new URL(req.url);if(u.pathname==='/fixture/source-trust')return Response.json(await env.SOURCE_TRUST.sign(await req.json(),{jwt:req.headers.get('cf-access-jwt-assertion'),origin:req.headers.get('origin')}));const routed=new Request(${q(origin)}+u.pathname,{method:req.method,headers:req.headers,body:req.body});return await ownerPolicyStepUpHTTP(routed,env)||new Response(null,{status:404})}}`);
 const services=[
 worker('stepup',n1,[...text({...common,OWNER_POLICY_STEPUP_ENABLED:'true',OWNER_POLICY_PASSKEY_MODE:'legacy-gate',LEGACY_GATE_OWNER_EMAIL:email}),'(name="OWNER_POLICY_STEPUP_STATE",durableObjectNamespace=(className="OwnerPolicyStepUpState"))',svc('LEGACY_GATE_PASSKEY_POLICY','legacy','Legacy'),svc('BASELINE_POLICY_SIGNER','signer','BaselinePolicySigner')],',durableObjectNamespaces=[(className="OwnerPolicyStepUpState",uniqueKey="baseline-policy-fixture",enableSql=true)],durableObjectStorage=(localDisk="disk")'),
 worker('signer',n2,[...text({...common,BASELINE_POLICY_SIGNER_ENABLED:'true',BASELINE_JOIN_TRUST_SIGNER_ENABLED:'true',JOIN_SOURCE_BOOTSTRAP_PINS:q(sourcePins),SYNC_AUTHORITY_STATUS_MODE:'production',SYNC_AUTHORITY_GRAPH_ID:graph,BASELINE_POLICY_SIGNING_PRIVATE_JWK:q(priv),BASELINE_POLICY_DEVICE_PIN:q(pin),BASELINE_POLICY_OWNER_FINGERPRINT:ownerFP,BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT:b64(Buffer.alloc(32,2))}),svc('BASELINE_POLICY_AUTHORIZATION','stepup','BaselinePolicyAuthorization'),svc('BASELINE_POLICY_ELIGIBILITY','eligibility','Eligibility'),svc('JOIN_SOURCE_BASELINE_EVIDENCE','eligibility','Eligibility')]),
 worker('gate',['gate',...n3],[...text({...common,GATE_OWNER_POLICY_STEPUP_ENABLED:'true'}),svc('OWNER_POLICY_STEPUP','stepup','OwnerPolicyStepUp'),svc('SOURCE_TRUST','signer','BaselineJoinTrustSigner')]),
 worker('legacy',['legacy'],[]),worker('eligibility',['eligibility'],[]),'(name="jwks",worker=(compatibilityDate="2026-12-17",modules=['+modules(['jwks'])+']))','(name="disk",disk=(path="state",writable=true))'];
 await writeFile(join(cwd,'flow.capnp'),'using Workerd=import "/workerd/workerd.capnp";const config:Workerd.Config=(services=['+services.join(',')+'],sockets=[(name="test",address="127.0.0.1:'+port+'",http=(),service="gate")]);');
 child=spawn(process.env.WORKERD_BIN??'workerd',['serve','flow.capnp','config'],{cwd});closed=once(child,'close');let log='',timer:any;const ready=new Promise<void>(resolve=>{const f=(x:any)=>{log+=x;if(log.includes('Listening on'))resolve()};child.stdout.on('data',f);child.stderr.on('data',f);});try{await Promise.race([ready,closed.then(()=>{throw Error(log)}),new Promise((_,reject)=>{timer=setTimeout(()=>reject(Error(log)),8000)})]);}finally{clearTimeout(timer);}
 const first=b64(q({alg:'RS256',kid:'fixture'}))+'.'+b64(q({iss:team,sub:owner,aud:['fixture-aud'],type:'app',email,iat:now,exp:now+300})),jwt=first+'.'+b64(sign('RSA-SHA256',Buffer.from(first),access.privateKey));
 const req=(path:string,body:unknown)=>fetch('http://127.0.0.1:'+port+path,{method:'POST',headers:{'content-type':'application/json',origin,'cf-access-jwt-assertion':jwt},body:q(body),signal:AbortSignal.timeout(10000)});
 const begin={kind:'baseline',proposal},r=await req('/v1/owner/policy/challenge',begin);
 assert.equal(r.status,200,log+' '+await r.clone().text());const options=await r.json();assert.equal(options.challenge,challenge);
 const assertion={credentialId:cred,userHandle:null,clientDataJSON:b64('synthetic client'),authenticatorData:b64(Buffer.alloc(37)),signature:b64(Buffer.alloc(8,1))};
 const finish={...begin,assertion};const approved=await req('/v1/owner/policy/commit',finish);
 assert.equal(approved.status,200,log+' '+await approved.clone().text());const result=await approved.json();const p=JSON.parse(result.policy);
 const publicKey=createPublicKey({key:Buffer.from(result.owner_public_der,'base64'),format:'der',type:'spki'});
 assert.ok(verify('sha256',Buffer.from('wick/control-plane-local-baseline-policy/v1\0'+q(p.policy)),publicKey,Buffer.from(p.signature,'base64')));
 assert.equal((await req('/v1/owner/policy/commit',finish)).status,403);
 const sr=await req('/fixture/source-trust',decision);assert.equal(sr.status,200);const delegation=await sr.json();assert.ok(delegation);assert.deepEqual(delegation.claims.pins,sourcePins);assert.ok(verify('sha256',Buffer.from('wick/control-plane/source-join-trust/v1\0'+q(delegation.claims)),publicKey,Buffer.from(delegation.signature,'base64')));
 assert.equal(await (await req('/fixture/source-trust',{...decision,receiptDigest:'9'.repeat(64)})).json(),null);
 if(process.env.WICK_SOURCE_TRUST_VECTOR)await writeFile(process.env.WICK_SOURCE_TRUST_VECTOR,q({ownerDER:result.owner_public_der,delegation}));
 console.log('PASS actual Workerd private source trust signer, baseline callback reentrancy, SQLite one-shot authorization and signed exact native policy; synthetic legacy and eligibility services.');
}finally{child?.kill();await closed?.catch(()=>{});await rm(cwd,{recursive:true,force:true});}
