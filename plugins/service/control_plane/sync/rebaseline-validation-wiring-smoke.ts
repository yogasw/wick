// Local test-only production-shaped named Join/RKMS/Envelope graph. Actual
// JoinAuthorityRegistry SQLite DO and WorkspaceRecoveryRewrapper capability;
// generated fixture identities, retained OwnerState and signed physical authority.
// Only synthetic provider evidence and storage are used.
// No real Cloudflare state, route, provider, secret, bucket or owner data.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { build } from 'esbuild';
import { XWing } from '@hpke/hybridkem-x-wing';
import {KeyObject, sign as nodeSign, generateKeyPairSync} from 'node:crypto';
import {canonicalPhysicalOwnerProposal,physicalProposalDigest,physicalLocalDomain} from './physical-owner-contract.ts';
import {physicalPolicyDomain,physicalSignatureText,physicalHex} from './physical-delta-policy.ts';
import {digest} from '../worker/src/auth.ts';
const dir = await mkdtemp(join(tmpdir(), 'wick-rebaseline-validation-wiring-')),
  port = Number(process.env.WORKERD_TEST_PORT ?? '19870');
let proc, closed;
const b64 = (b: Uint8Array) => Buffer.from(b).toString('base64url');
const hash = async (b: Uint8Array) =>
  Buffer.from(await crypto.subtle.digest('SHA-256', b)).toString('hex');
try {
  await mkdir(join(dir, 'state'));
  const entry = `
 import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
 import {SQLiteStore} from './worker/src/store.ts';
 import {machineFetch} from './worker/src/machine-ingress.ts';
 import {canonicalNativePreparedEnvelopes,nativeRebaselineCandidateDigest,nativeRebaselinePreparationDigest} from './sync/rebaseline-candidate-authority.ts';
 import {decodeRebaselineRPC} from './sync/rebaseline-rpc.ts';
 import {OwnerPolicyStepUpState} from './sync/owner-policy-stepup-entrypoint.ts';
 import {ChunkProgressRegistry} from './sync/chunk-progress-entrypoint.ts';
 import {createPhysicalRuntime} from './sync/physical-delta-runtime.ts';
 import {verifyHistoricalPhysicalRoot} from './sync/physical-delta-signer.ts';
 import {parseEnvelopeScope} from './sync/key-envelope-contract.ts';
 export {BaselinePolicyDelivery} from './sync/owner-policy-stepup-entrypoint.ts';
 export {JoinAuthorityRegistry,PrivateJoinR2Envelope} from './sync/database-join-entrypoint.ts';
 export {WorkspaceRecoveryRewrapper} from './kms/workspace-recovery-rewrap.ts';
 export {KeyEnvelopeRegistry} from './sync/key-envelope-entrypoint.ts';
 // Test-only subclasses seed only disposable synthetic retained rows. The
 // production owner constructor, readiness, enrolment and derive are inherited.
 export class FixtureOwner extends OwnerPolicyStepUpState {
  fixtureSeed(){
   const data=JSON.parse(this.env.TEST_OWNER_ROWS),store=new SQLiteStore(this.ctx.storage);
   store.atomic(tx=>{for(const [key,value] of Object.entries(data))tx.put(key,value);});
  }
  candidateCount(){
   const data=new SQLiteStore(this.ctx.storage).get('rebaseline:candidate:'+JSON.stringify(['lab','source']));
   return data?1:0;
  }
 }
 export class FixtureState extends ChunkProgressRegistry {
  constructor(ctx,env){
   super(ctx,env);this.store=new SQLiteStore(ctx.storage);
   const e=JSON.parse(env.TEST_CURRENT_EVIDENCE);
   this.fixture=e;
   const root=async p=>p.baselineManifestSHA256===e.manifestSHA256?e.root:null;
   const evidence=async(p,observe=()=>{})=>{
    observe('old-root');
    if(p.baselineManifestSHA256!==e.manifestSHA256)throw Error('fixture root');
    observe('workspace-replica');
    if(env.TEST_WORKSPACE_MIRROR!=='true')throw Error('fixture workspace replica unavailable');
    return {root:e.root,current:e.current,workspaceRecoveryFingerprint:e.workspaceRecoveryFingerprint,
      workspaceRecoveryEnvelopeSHA256:e.workspaceRecoveryEnvelopeSHA256};
   };
   this.fixturePhysical=createPhysicalRuntime({...env,
    KEY_ENVELOPE_POLICY_MANAGER:{initialApproved:async()=>true},
    KEY_ENVELOPE_READINESS:{resolveCommitted:async q=>parseEnvelopeScope({...q,
      recoveryFingerprint:e.recoveryFingerprint,envelopeSHA256:e.deltaEnvelopeSHA256}),verifyReplica:async()=>true},
    PHYSICAL_DELTA_STORAGE:{put:async()=>{throw Error('unexpected storage write');},read:async()=>{throw Error('unexpected storage read');}},
    PHYSICAL_DELTA_SIGNER:{verifyRoot:r=>verifyHistoricalPhysicalRoot(r,env.CHUNK_RECEIPT_PRIVATE_JWK),
      sign:async()=>{throw Error('unexpected sign');},verify:async()=>false}},this.store,root,evidence);
  }
  count(){return this.store.get('provider')??0;}
  async fixtureSeed(){
   if(this.env.TEST_SOURCE_READY!=='true')return false;
   const p=this.fixture.physicalPolicy;
   if(!await this.fixturePhysical.installPhysicalPolicy(p.policy,p.signature))throw Error('fixture policy install');
   await this.fixturePhysical.ensureInitialized(p.policy.chain,{nodeId:'source',token:'fixture',sequence:2,proof:'A'.repeat(86)});
   return true;
  }
  async rebaselineCurrent(raw){
   let stage='physical-current';
   try{return JSON.stringify({evidence:await this.fixturePhysical.rebaselineCurrent(decodeRebaselineRPC(raw,4096),v=>{stage=v;})});}
   catch{return JSON.stringify({blockedStage:stage});}
  }
  fail(){this.store.atomic(tx=>tx.put('provider',(tx.get('provider')??0)+1));throw Error('unexpected provider call');}
  readStagedRebaselineEvidence(){return this.fail();}
  stagedValidationFence(){return this.fail();}
  readStagedRebaselineChunk(){return this.fail();}
 }
 export class FixtureIdentity extends WorkerEntrypoint {
  verifyOwner(){throw Error('unexpected owner operation');}
  verifyRecipient(){return false;}
  strategyReady(){return false;}
  verifiedSource(){return null;}
  consume(){return false;}
  evidence(){return null;}
  committedChunk(){return false;}
  isProofRegisteredAndNotRevoked(w,n){return w==='lab'&&['source','validator'].includes(n);}
  async rebaselineValidatorIdentity(w,s,n,g){return w==='lab'&&s==='source'&&n==='validator'&&g==='1'.repeat(64)?{nodeId:n,recoveryFingerprint:this.env.TEST_RECOVERY_FP,recoveryPublic:this.env.TEST_RECOVERY_PUBLIC,proofPublicJWK:JSON.parse(this.env.TEST_PROOF_PUBLIC),proofFingerprint:this.env.TEST_PROOF_FINGERPRINT,mode:'detached-r2-restore-v1',live:true}:null;}
  authenticateIntent(w,n,t,seq,p,i){return w==='lab'&&['source','validator'].includes(n)&&t==='fixture'&&[1,2].includes(seq)&&p==='A'.repeat(86)&&JSON.parse(i).actor_node===n?{workspace:w,nodeId:n}:null;}
  // Only readiness methods are used; no signing or storage mutation.
  signRebaseline(){throw Error('unexpected approval signing');}
  beginMapping(){throw Error('unexpected passkey');}
  finishMapping(){throw Error('unexpected passkey');}
  rebaselineReady(){return true;}
  verifyRebaseline(){throw Error('unexpected staged mirror');}
  mirrorRebaseline(){throw Error('unexpected staged mirror');}
  recordRebaselineAssignment(){throw Error('unexpected grant notification');}
  clearRebaselineAssignment(){throw Error('unexpected grant notification');}
 }
 export class Probe extends WorkerEntrypoint {
  async run(){
   const e=this.env,j=e.JOIN_REGISTRY.getByName('lab'),f=e.CHUNK_PROGRESS.getByName('lab'),o=e.OWNER_POLICY_STEPUP_STATE.getByName('lab'),v='validator';
   const deny=async(fn)=>{try{await fn();return false;}catch{return true;}};
   const poll={action:'rebaseline_validation_poll',workspace:'lab',actor_node:v,operationId:'a'.repeat(64),validatorNode:v};
   const cred={nodeId:v,token:'fixture',sequence:1,proof:'A'.repeat(86)};
   const ready=await j.rebaselineReady(),kmsReady=await e.WORKSPACE_RECOVERY_REWRAPPER.rebaselineReady();
   const missing=ready?JSON.parse(await e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify(cred))).permit===null:await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify(cred)));
   const self=await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify({...poll,actor_node:'source',validatorNode:'source'}),JSON.stringify({...cred,nodeId:'source'})));
   const invalid=await deny(()=>e.ENVELOPE.rebaselineValidation('poll',JSON.stringify(poll),JSON.stringify({...cred,token:'wrong'})));
   const badRoute=await deny(()=>e.ENVELOPE.rebaselineValidation('generic_read',JSON.stringify(poll),JSON.stringify(cred)));
   const prepare=await deny(()=>j.prepare({}));
   const rewrap=await deny(()=>e.WORKSPACE_RECOVERY_REWRAPPER.rewrapRebaseline({},{}));
   const now=Math.floor(Date.now()/1000),op='a'.repeat(64),graph='1'.repeat(64);
   const H=c=>c.repeat(64),candidate=JSON.parse(e.TEST_NATIVE_CANDIDATE);
   await o.fixtureSeed();await f.fixtureSeed();
   const ownerReady=await o.rebaselinePrivateReady(),chunkReady=await f.rebaselineReady(),
     keyReady=await e.KEY_ENVELOPE_REGISTRY.getByName('lab').rebaselinePrivateReady();
   const reversed=Object.fromEntries(Object.entries(candidate).reverse()),oldOrderDenied=await deny(()=>canonicalNativePreparedEnvelopes(reversed,'lab',graph,now));
   const h=await nativeRebaselineCandidateDigest(candidate),intent={action:'propose_rebaseline_candidate',workspace:'lab',actor_node:'source',candidateSHA256:h};
   const sourceCred={nodeId:'source',token:'fixture',sequence:1,proof:'A'.repeat(86)};
   const edge={...e,DASHBOARD_ORIGIN:'https://owner.example',GATE_MACHINE_ORIGIN:'https://machine.example',
     GATE_MACHINE_INGRESS_ENABLED:'true',NODE_REQUEST_AUTH:'proof-v1',ENROLLED_SYNC_CHUNK_IDENTITY:'true',
     GATE_OWNER_POLICY_STEPUP_ENABLED:'true',GATE_REBASELINE_OWNER_SETUP_ENABLED:e.REBASELINE_OWNER_APPROVAL_ENABLED,
     GATE_MACHINE_RATE_LIMITER:{limit:()=>({success:true})},JOIN_R2_ENVELOPE:e.ENVELOPE};
   const b64=v=>btoa(JSON.stringify(v)).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
   const request=(i,body=candidate)=>new Request('https://machine.example/v1/device/rebaseline-source/propose',
     {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','content-type':'application/json','content-length':String(JSON.stringify(body).length),
       'Wick-Chunk-Intent':b64(i),'Wick-Chunk-Credential':b64(sourceCred)},body:JSON.stringify(body)});
   // Full historical native preparation enters the same deployed named
   // Gate → Security delivery → real OwnerState recovery path before proposal.
   const expiredOp=H('b'),expired={...candidate.preparation,operationId:expiredOp,
     snapshotId:'rb-'+expiredOp,keyId:'rb-data-'+expiredOp,deltaKeyId:'rb-delta-'+expiredOp,
     issuedAt:now-120,expiresAt:now-1};
   const expiredDigest=await nativeRebaselinePreparationDigest(expired),recoverIntent={
     action:'recover_expired_rebaseline_preparation',workspace:'lab',actor_node:'source',operationId:expiredOp,
     preparationSHA256:expiredDigest,priorPhysicalProvisionSHA256:expired.priorPhysicalProvisionSHA256,
     expiresAt:expired.expiresAt};
   const recoverRequest=(i= recoverIntent,body=expired,auth=sourceCred)=>new Request(
     'https://machine.example/v1/device/rebaseline-source/recover_expired',
     {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','content-type':'application/json',
       'content-length':String(JSON.stringify(body).length),'Wick-Chunk-Intent':b64(i),
       'Wick-Chunk-Credential':b64(auth)},body:JSON.stringify(body)});
   const recovered=await machineFetch(recoverRequest(),edge);
   const recoveredBody=recovered.ok?await recovered.json():null;
   const recoveryExact=!!recoveredBody&&JSON.stringify(recoveredBody)===JSON.stringify({
     status:'expired-unsigned-abandoned',operationId:expiredOp,preparationSHA256:expiredDigest});
   const replay=recovered.ok?await machineFetch(recoverRequest(recoverIntent,expired,{...sourceCred,sequence:2}),edge):null;
   const recoveryIdempotent=!!replay?.ok&&JSON.stringify(await replay.json())===JSON.stringify(recoveredBody);
   const continuationIntent={...recoverIntent,action:'recover_rebaseline_continuation',continuationGrantSHA256:H('d')};
   const continuationDenied=await machineFetch(new Request('https://machine.example/v1/device/rebaseline-source/recover_continuation',
     {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','content-type':'application/json',
       'content-length':String(JSON.stringify(expired).length),'Wick-Chunk-Intent':b64(continuationIntent),
       'Wick-Chunk-Credential':b64({...sourceCred,sequence:3})},body:JSON.stringify(expired)}),edge);
   const recoverBadBody=await machineFetch(recoverRequest(recoverIntent,{...expired,unexpected:true}),edge);
   const recoverBadDigest=await machineFetch(recoverRequest({...recoverIntent,preparationSHA256:H('c')}),edge);
   const recoverBadOrder=await machineFetch(recoverRequest(recoverIntent,Object.fromEntries(Object.entries(expired).reverse())),edge);
   const ackIntent={action:'read_rebaseline_candidate_ack',workspace:'lab',actor_node:'source',operationId:candidate.preparation.operationId,
     preparationSHA256:await nativeRebaselinePreparationDigest(candidate.preparation),priorPhysicalProvisionSHA256:candidate.preparation.priorPhysicalProvisionSHA256,candidateSHA256:h};
   const ackRequest=(i=ackIntent,auth=sourceCred)=>new Request('https://machine.example/v1/device/rebaseline-source/ack',
     {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','content-length':'0','Wick-Chunk-Intent':b64(i),'Wick-Chunk-Credential':b64(auth)}});
   const beforeAck=await machineFetch(ackRequest(),edge);
   const beforeAckStatus=beforeAck.status,beforeAckAbsent=beforeAck.ok&&(await beforeAck.json()).status==='not-recorded';
   const sourceResponse=await machineFetch(request(intent),edge);
   const actualSourceBody=sourceResponse.ok?await sourceResponse.clone().json():null;
   const afterAck=await machineFetch(ackRequest(),edge);
   const afterAckStatus=afterAck.status,afterAckBody=afterAck.ok?await afterAck.json():null;
   const afterAckExact=!!actualSourceBody&&afterAckBody?.status==='recorded-current'&&afterAckBody?.proposalSHA256===actualSourceBody.proposalSHA256;
   const badAck=await machineFetch(ackRequest({...ackIntent,candidateSHA256:H('6')}),edge);
   const badAckProof=await machineFetch(ackRequest(ackIntent,{...sourceCred,nodeId:'recipient'}),edge);

   const sourceBadOrder=await machineFetch(request(Object.fromEntries(Object.entries(intent).reverse())),edge);
   const sourceBadDigest=await machineFetch(request({...intent,candidateSHA256:H('6')}),edge);
   const sourceBadCandidate=await machineFetch(request(intent,reversed),edge);
   const validator=await machineFetch(new Request('https://machine.example/v1/device/rebaseline-validation/poll',
      {method:'POST',headers:{'cf-connecting-ip':'192.0.2.1','Wick-Rebaseline-Validation-Intent':b64(poll),
       'Wick-Rebaseline-Validation-Credential':b64(cred)}}),edge);
   const ownerProof={jwt:e.TEST_OWNER_JWT,origin:'https://owner.example'};
   const ownerOverview=await o.rebaselineOverview(ownerProof);
   const deniedOverview=await o.rebaselineOverview({jwt:'invalid',origin:'https://owner.example'});
   return {ready,kmsReady,missing,self,invalid,badRoute,prepare,rewrap,privateProviderCalls:await f.count(),
     recoverStatus:recovered.status,recoveryExact,recoveryIdempotent,continuationDenied:continuationDenied.status,recoverBadBody:recoverBadBody.status,
     recoverBadDigest:recoverBadDigest.status,recoverBadOrder:recoverBadOrder.status,
     beforeAckStatus,beforeAckAbsent,afterAckStatus,afterAckExact,badAckStatus:badAck.status,badAckProofStatus:badAckProof.status,
     sourceStatus:sourceResponse.status,sourceBadOrder:sourceBadOrder.status,sourceBadDigest:sourceBadDigest.status,
     sourceBadCandidate:sourceBadCandidate.status,validatorStatus:validator.status,oldOrderDenied,
     candidateCount:await o.candidateCount(),ownerReady,chunkReady,keyReady,
     candidateCurrent:JSON.parse(await o.rebaselineCurrent('lab','source',graph))!==null,
     ownerStage:ownerOverview?.blockedStage??null,ownerRows:ownerOverview?.rows?.length??0,ownerDenied:deniedOverview===null};
  }
 }
 `;
  const bundled = await build({
    stdin: {
      contents: entry,
      resolveDir: fileURLToPath(new URL('../', import.meta.url)),
      loader: 'ts'
    },
    bundle: true,
    platform: 'browser',
    external: ['cloudflare:workers', 'node:crypto', 'crypto'],
    format: 'esm',
    write: false
  });
  await writeFile(join(dir, 'security.mjs'), bundled.outputFiles[0].text);
  await writeFile(
    join(dir, 'front.mjs'),
    `export default{async fetch(r,e){const name=new URL(r.url).pathname.slice(1);return Response.json(await e[name].run());}}`
  );
  const [signer, owner, proof] = await Promise.all(
    [0, 1, 2].map(() =>
      crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
    )
  );
  const priv = JSON.stringify(await crypto.subtle.exportKey('jwk', signer.privateKey)),
    onlyPublic = async (key: CryptoKey) => {
      const { kty, crv, x, y } = await crypto.subtle.exportKey('jwk', key);
      return JSON.stringify({ kty, crv, x, y });
    };
  const ownerPin = await onlyPublic(owner.publicKey),
    proofPublic = await onlyPublic(proof.publicKey),
    kem = new XWing(),
    seed = crypto.getRandomValues(new Uint8Array(32)),
    wrongSeed = crypto.getRandomValues(new Uint8Array(32));
  const pub = new Uint8Array(
      await kem.serializePublicKey((await kem.generateKeyPairDerand(seed)).publicKey)
    ),
    recipient = new Uint8Array(
      await kem.serializePublicKey(
        (await kem.generateKeyPairDerand(crypto.getRandomValues(new Uint8Array(32)))).publicKey
      )
    );
  const pubFp = await hash(pub),
    recipientFP = await hash(recipient),
    seedText = b64(seed),
    wrongSeedText = b64(wrongSeed);
  seed.fill(0);
  wrongSeed.fill(0);
  // Expired historical baseline metadata and current physical policy use
  // actual independent synthetic signatures. No real provider or keys.
  const graph = '1'.repeat(64), workspace = 'lab', node = 'source', H = (c: string) => c.repeat(64);
  const now = Math.floor(Date.now()/1000), sec = now - 1800, recovery = H('e');
  const fp = async (key: CryptoKey) => {
    const {crv,kty,x,y}=await crypto.subtle.exportKey('jwk',key);
    return digest(JSON.stringify({crv,kty,x,y}));
  };
  const ownerFP=await fp(owner.publicKey),receiptFP=await fp(signer.publicKey),custodyFP=await fp(proof.publicKey);
  const signDER=(key:CryptoKey,domain:string,body:unknown)=>nodeSign('sha256',Buffer.from(domain+JSON.stringify(body)),KeyObject.from(key)).toString('base64');
  const manifestSHA256=H('b'),claims=(issued:number)=>['wick-chunk-receipt-v1',manifestSHA256,workspace,'all',node,node,'base','snapshot',1,1,0,1024,1025,H('c'),issued,issued+900];
  const root={claims:claims(sec),signature:signDER(signer.privateKey,'wick/snapshot-chunk-receipt/v1\0',claims(sec))};
  const current={claims:claims(now-300),signature:signDER(signer.privateKey,'wick/snapshot-chunk-receipt/v1\0',claims(now-300))};
  const rootDigest=await physicalHex(JSON.stringify(root));
  const chain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'old-delta',keyEpoch:1,graphId:graph,rootReceiptSHA256:rootDigest,policyEpoch:1};
  const remote={chain,baselineManifestSHA256:manifestSHA256,baselineKeyId:'snapshot',baselineKeyEpoch:1,baselinePolicyEpoch:1,recoveryFingerprint:recovery,baselineEnvelopeSHA256:H('6'),deltaEnvelopeSHA256:H('7'),maxCipherBytes:1024,issuedAt:now-600,expiresAt:now+18000};
  const remoteSignature=physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},owner.privateKey,new TextEncoder().encode(physicalPolicyDomain+JSON.stringify(remote)))));
  const trust={format:'wick-control-plane-baseline-trust-v1',workspace,node_id:node,owner_fingerprint:ownerFP,graph_id:graph,receipt_fingerprint:receiptFP,receipt_public_path:'/protected/receipt.der',recovery_fingerprint:recovery,recovery_private_path:'/custody/recovery.key',issued_at:sec,expires_at:sec+900,request_interval_millis:4000,custody_mode:'same-node-local',local_loss_accepted:true};
  const source={format:'wick-control-plane-local-baseline-policy-v1',workspace,node_id:node,revision:'first',issued_at:sec,expires_at:sec+900,allow_backup:true,allow_restore:true,capture:{Source:'/source/wick.sqlite',Scratch:'/scratch/backup',SpoolPath:'/spool/backup.bin',Scope:{Workspace:workspace,Sender:node,Receiver:node,SnapshotID:'base',Dataset:'all',KeyID:'snapshot',PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,ExpectedSchema:H('3'),MaxPlainBytes:192<<20,SpoolQuotaBytes:200<<20,ScratchQuotaBytes:210<<20},wrapped_key_ref:'key-ref',recovery_fingerprint:recovery,receipt_fingerprint:receiptFP,transport_endpoint:'https://device.example.test/v1/chunks',restore_cipher_dir:'/restore/bytes',recovery_target:'/recovery/target',graph_id:graph,remote_policy_epoch:1,envelope_sha256:remote.baselineEnvelopeSHA256,source_device:1,source_inode:2,custody_mode:'same-node-local',local_loss_accepted:true};
  const trustSig=signDER(owner.privateKey,'wick/control-plane/baseline-trust/v1\0',trust),sourceSig=signDER(owner.privateKey,'wick/control-plane-local-baseline-policy/v1\0',source);
  const ownerDER=Buffer.from(await crypto.subtle.exportKey('spki',owner.publicKey)).toString('base64');
  const localPolicy=canonicalPhysicalOwnerProposal({trust,trust_signature:trustSig,source_signature:sourceSig,policy:{format:'wick-control-plane-physical-provisioning-v1',remote,source,receipt_public_path:trust.receipt_public_path,local_wrapped_sha256:H('4'),journal_dir:'/state/physical-chain',max_changed_bytes:512,request_interval_millis:4000}},workspace,now);
  const pd=await physicalProposalDigest(localPolicy);
  const local={format:localPolicy.policy.format,remote,remote_signature:remoteSignature,source,receipt_public_path:trust.receipt_public_path,local_wrapped_sha256:localPolicy.policy.local_wrapped_sha256,journal_dir:localPolicy.policy.journal_dir,max_changed_bytes:512,request_interval_millis:4000};
  const provisioning=JSON.stringify({owner_public_der:ownerDER,policy:local,signature:signDER(owner.privateKey,physicalLocalDomain,local)});
  const native={preparation:{format:'wick-control-plane-rebaseline-preparation-v1',operationId:H('a'),workspace,sourceNode:node,graphId:graph,priorManifestSHA256:manifestSHA256,priorPhysicalProvisionSHA256:await physicalHex(provisioning),priorChain:chain,priorHead:{generation:1,receiptSHA256:rootDigest},snapshotId:'rb-'+H('a'),keyId:'rb-data-'+H('a'),keyEpoch:2,policyEpoch:2,deltaKeyId:'rb-delta-'+H('a'),deltaKeyEpoch:2,localRecoveryFingerprint:recovery,workspaceRecoveryFingerprint:pubFp,issuedAt:now-1,expiresAt:now+300},localEnvelopeSHA256:H('2'),workspaceEnvelopeSHA256:H('3'),deltaEnvelopeSHA256:H('4'),deltaLocalWrappedSHA256:H('5')};
  const ownerRows={['owner-policy:initial-setup:'+node]:{workspace,node,blocked:false,envelopeApproved:true,scopeApproved:true,signed:{trust:JSON.stringify({trust,signature:trustSig}),policy:JSON.stringify({policy:source,signature:sourceSig}),owner_public_der:ownerDER}},['owner-policy:physical-device:'+node]:pd,['owner-policy:physical:'+pd]:{workspace,node,digest:pd,installed:true,consumed:true,policyExpiresAt:remote.expiresAt*1000,prepared:{proposalSHA256:pd,workspace,actor_node:node,provisioning}}};
  const sourcePin={node_id:node,graph_id:graph,receipt_fingerprint:receiptFP,recovery_fingerprint:recovery,receipt_public_path:trust.receipt_public_path,recovery_private_path:trust.recovery_private_path,transport_endpoint:source.transport_endpoint,source_device:1,source_inode:2,source_uid:0,source:source.capture.Source,scratch:source.capture.Scratch,spool_path:source.capture.SpoolPath,expected_schema:source.capture.ExpectedSchema,key_id:'snapshot',wrapped_key_ref:'key-ref',restore_cipher_dir:source.restore_cipher_dir,recovery_target:source.recovery_target,custody_mode:'same-node-local',local_loss_accepted:true,max_plain_bytes:192<<20,max_spool_quota_bytes:200<<20,max_scratch_quota_bytes:210<<20};
  const {kty,crv,x,y,d}=await crypto.subtle.exportKey('jwk',owner.privateKey);
  const ownerPrivate=JSON.stringify({kty,crv,x,y,d}),activationPublic=await onlyPublic(signer.publicKey);
  const custodyPin={publicJWK:proofPublic,custodySignerFingerprint:custodyFP,localCustodyRef:H('8'),corePQPublicFingerprint:H('9'),corePQBundleSHA256:H('0')};
  const currentEvidence={root,current,manifestSHA256,physicalPolicy:{policy:remote,signature:remoteSignature},workspaceRecoveryFingerprint:pubFp,workspaceRecoveryEnvelopeSHA256:H('8'),recoveryFingerprint:recovery,deltaEnvelopeSHA256:remote.deltaEnvelopeSHA256};
  const access=generateKeyPairSync('rsa',{modulusLength:2048}),team='https://fixture.cloudflareaccess.com',aud='fixture-gate',actor='fixture-owner',email='owner@example.test';
  const head=Buffer.from(JSON.stringify({alg:'RS256',kid:'fixture'})).toString('base64url');
  const claimsJSON=Buffer.from(JSON.stringify({iss:team,sub:actor,email,type:'app',aud:[aud],iat:now,exp:now+600})).toString('base64url');
  const signedJWT=head+'.'+claimsJSON,ownerJWT=signedJWT+'.'+nodeSign('RSA-SHA256',Buffer.from(signedJWT),access.privateKey).toString('base64url');
  await writeFile(join(dir,'jwks.mjs'),'export default{fetch(){return Response.json('+JSON.stringify({keys:[{...access.publicKey.export({format:'jwk'}),kid:'fixture'}]})+');}}');
  const text = (name: string, value: string) => `(name="${name}",text=${JSON.stringify(value)})`,
    binding = (name: string, service: string, entrypoint: string) =>
      `(name="${name}",service=(name="${service}",entrypoint="${entrypoint}"))`,
    durable = (name: string, cls: string) =>
      `(name="${name}",durableObjectNamespace=(className="${cls}"))`;
  const worker = (name: string, module: string, bindings: string[], extra = '') =>
    `(name="${name}",worker=(compatibilityDate="2026-12-17",modules=[(name="${module}.mjs",esModule=embed "${module}.mjs")],bindings=[${bindings.join(',')}]${extra}))`;
  const variants = ['off', 'partial', 'wrongkey', 'missingmirror', 'on'];
  const services = variants.map((name) => {
    const flags = [
      text('WORKSPACE_ID', 'lab'),
      text('JOIN_GRAPH_ID', '1'.repeat(64)),
      text('SYNC_AUTHORITY_GRAPH_ID', '1'.repeat(64)),
      text('TEST_SOURCE_READY',['on','missingmirror'].includes(name)?'true':'false'),
      text('TEST_WORKSPACE_MIRROR',name==='missingmirror'?'false':'true'),
      text('OWNER_POLICY_PASSKEY_MODE','legacy-gate'),
      text('PHYSICAL_DELTA_OWNER_ENABLED','true'),
      text('PHYSICAL_DELTA_ENABLED','true'),
      text('SYNC_AUTHORITY_STATUS_MODE','production'),
      text('BASELINE_POLICY_OWNER_FINGERPRINT',ownerFP),
      text('BASELINE_POLICY_DEVICE_PIN',JSON.stringify(sourcePin)),
      text('BASELINE_POLICY_SIGNING_PRIVATE_JWK',ownerPrivate),
      text('CHUNK_RECEIPT_PRIVATE_JWK',priv),
      text('REBASELINE_ACTIVATION_PUBLIC_JWK',activationPublic),
      text('REBASELINE_SOURCE_CUSTODY_PIN',JSON.stringify(custodyPin)),
      text('REBASELINE_TARGET_SCHEMA_SHA256',H('9')),
      text('KEY_ENVELOPE_ENABLED','true'),
      text('KEY_ENVELOPE_R2_REQUIRED','false'),
      text('WORKSPACE_RECOVERY_REQUIRED','false'),
      text('TEST_OWNER_ROWS',JSON.stringify(ownerRows)),
      text('TEST_NATIVE_CANDIDATE',JSON.stringify(native)),
      text('TEST_CURRENT_EVIDENCE',JSON.stringify(currentEvidence)),
      text('TEST_PROOF_FINGERPRINT',custodyFP),
      text('TEST_OWNER_JWT',ownerJWT),text('DASHBOARD_ORIGIN','https://owner.example'),
      text('ACCESS_TEAM_URL',team),text('ACCESS_AUDIENCE',aud),text('ACCESS_OWNER_SUB',actor),
      text('LEGACY_GATE_OWNER_EMAIL',email),
      text('JOIN_MODE', 'reviewed'),
      text('JOIN_SIGNING_JWK', priv),
      text('JOIN_R2_RESTORE_ENABLED', 'true'),
      text('OWNER_POLICY_STEPUP_ENABLED', 'true'),
      text('JOIN_PASSKEY_REQUIRED', 'true'),
      text('WORKSPACE_RECOVERY_DEPOSIT_ENABLED', 'true'),
      text('WORKSPACE_RECOVERY_RELEASE_ENABLED', 'true'),
      text('WORKSPACE_RECOVERY_PRIVATE', name === 'wrongkey' ? wrongSeedText : seedText),
      text('WORKSPACE_RECOVERY_PUBLIC', b64(pub)),
      text('WORKSPACE_RECOVERY_FINGERPRINT', pubFp),
      text('TEST_RECOVERY_FP', recipientFP),
      text('TEST_RECOVERY_PUBLIC', b64(recipient)),
      text('TEST_PROOF_PUBLIC', proofPublic),
      text('REBASELINE_SOURCE_NODE_ID', 'source'),
      text('REBASELINE_VALIDATOR_NODE_ID', 'validator'),
      ...(name === 'off' ? [] : [text('REBASELINE_OWNER_APPROVAL_ENABLED', 'true')]),
      ...(name === 'partial' ? [] : [text('PHYSICAL_DELTA_POLICY_PUBLIC_JWK', ownerPin)])
    ];
    const binds = [
      ...flags,
      ...[
        'JOIN_OWNER_POLICY',
        'JOIN_SOURCE_CUSTODY',
        'JOIN_RECIPIENT_IDENTITY',
        'SYNC_NODE_IDENTITY',
        'JOIN_INVITATION_AUTHORIZATION',
        'JOIN_SOURCE_BASELINE_EVIDENCE',
        'JOIN_R2_CHUNK_EVIDENCE',
        'BASELINE_POLICY_SIGNER','LEGACY_GATE_PASSKEY_POLICY','KEY_ENVELOPE_R2_MIRROR',
        'CHUNK_STORAGE','CHUNK_READER','CHUNK_RECEIPT_SIGNER','PHYSICAL_DELTA_SIGNER'
      ].map((n) => binding(n, name, 'FixtureIdentity')),
      durable('JOIN_REGISTRY', 'JoinAuthorityRegistry'),
      durable('OWNER_POLICY_STEPUP_STATE', 'FixtureOwner'),
      durable('CHUNK_PROGRESS', 'FixtureState'),
      durable('KEY_ENVELOPE_REGISTRY', 'KeyEnvelopeRegistry'),
      binding('ENVELOPE', name, 'PrivateJoinR2Envelope'),
      binding('BASELINE_POLICY_DELIVERY',name,'BaselinePolicyDelivery'),
      binding('WORKSPACE_RECOVERY_REWRAPPER', name, 'WorkspaceRecoveryRewrapper')
    ];
    const classes = ['JoinAuthorityRegistry', 'FixtureState', 'FixtureOwner', 'KeyEnvelopeRegistry']
      .map(
        (cls) => `(className="${cls}",uniqueKey="validation-wiring-${name}-${cls}",enableSql=true)`
      )
      .join(',');
    return worker(
      name,
      'security',
      binds,
      `,globalOutbound="jwks",durableObjectNamespaces=[${classes}],durableObjectStorage=(localDisk="disk")`
    );
  });
  services.push(
    worker('jwks','jwks',[]),
    worker(
      'front',
      'front',
      variants.map((n) => binding(n, n, 'Probe'))
    ),
    '(name="disk",disk=(path="state",writable=true))'
  );
  await writeFile(
    join(dir, 'config.capnp'),
    'using Workerd=import "/workerd/workerd.capnp";\nconst config:Workerd.Config=(services=[' +
      services.join(',') +
      '],sockets=[(name="test",address="127.0.0.1:' +
      port +
      '",http=(),service="front")]);'
  );
  proc = spawn(process.env.WORKERD_BIN ?? 'workerd', ['serve', 'config.capnp', 'config'], {
    cwd: dir
  });
  closed = once(proc, 'close');
  let logs = '',
    timer;
  const ready = new Promise((resolve) => {
    const f = (b) => {
      logs += b;
      if (logs.includes('Listening on')) resolve();
    };
    proc.stdout.on('data', f);
    proc.stderr.on('data', f);
  });
  try {
    await Promise.race([
      ready,
      closed.then(() => {
        throw Error(logs);
      }),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(Error(logs)), 10000);
      })
    ]);
  } finally {
    clearTimeout(timer);
  }
  for (const name of variants) {
    const r = await fetch('http://127.0.0.1:' + port + '/' + name, {
      signal: AbortSignal.timeout(30000)
    });
    assert.equal(r.status, 200, logs + '\n' + (await r.clone().text()));
    assert.deepEqual(
      await r.json(),
      {
        ready: ['on','missingmirror'].includes(name),
        kmsReady: ['on','missingmirror'].includes(name),
        missing: true,
        self: true,
        invalid: true,
        badRoute: true,
        prepare: true,
        rewrap: true,
        privateProviderCalls: 0,
        recoverStatus:name==='off'?404:name==='on'?200:403,
        recoveryExact:name==='on',recoveryIdempotent:name==='on',continuationDenied:name==='off'?404:403,
        recoverBadBody:name==='off'?404:403,recoverBadDigest:name==='off'?404:403,recoverBadOrder:name==='off'?404:403,
        beforeAckStatus:name==='off'?404:name==='partial'?403:200,
        beforeAckAbsent:!['off','partial'].includes(name),afterAckStatus:name==='off'?404:name==='partial'?403:200,afterAckExact:name==='on',
        badAckStatus:name==='off'?404:['on','partial'].includes(name)?403:200,badAckProofStatus:name==='off'?404:403,
        sourceStatus: name==='off'?404:name==='on'?200:403,
        sourceBadOrder: name==='off'?404:403,
        sourceBadDigest: name==='off'?404:403,
        sourceBadCandidate: name==='off'?404:403,
        validatorStatus: name==='off'?404:['on','missingmirror'].includes(name)?200:403,
        oldOrderDenied:true,
        candidateCount: name==='on'?1:0,
        candidateCurrent:name==='on',ownerReady:['wrongkey','missingmirror','on'].includes(name),
        keyReady:['wrongkey','missingmirror','on'].includes(name),chunkReady:['missingmirror','on'].includes(name),
        ownerStage:name==='off'||name==='on'?null:name==='partial'?'readiness-owner':name==='wrongkey'?'readiness-validator':'workspace-replica',
        ownerRows:name==='on'?2:0,ownerDenied:true
      },
      name
    );
  }
  console.log(
    'PASS: actual Gate source ingress → Security → real OwnerState DO: exact expired preparation and idempotent recovery, candidate 200, missing replica 403 with authenticated owner stage, altered order/digest/extra keys denied; named Join/SQLite + RKMS validator poll, default-off/partial/wrong-key deny, no provider I/O'
  );
} finally {
  proc?.kill();
  await closed?.catch(() => {});
  await rm(dir, { recursive: true, force: true });
}
