import {createContinuationOwnerStepup,continuationRootKey} from './rebaseline-continuation.ts';
import {decodeRebaselineRPC,orderedRebaselineRPCApproval,orderedRebaselineRPCProposal,orderedRebaselineRPCActivation,orderedRebaselineRPCValidationAccess} from "./rebaseline-rpc.ts";
import {verifyRebaselineSourceCustody} from "./rebaseline-source-custody.ts";
import type {RebaselineValidationAccess} from "./chunk-progress.ts";
import test from 'node:test';
import assert from 'node:assert/strict';
import {DatabaseSync} from 'node:sqlite';
import {KeyObject,generateKeyPairSync,createHash,sign as nodeSign} from 'node:crypto';
import {digest as authDigest} from '../worker/src/auth.ts';
import {canonicalPhysicalOwnerProposal,physicalProposalDigest,physicalLocalDomain} from './physical-owner-contract.ts';
import {createLegacyOwnerPolicyStepUp} from './owner-policy-legacy-stepup.ts';
import {createRebaselineCandidateAuthority,nativeRebaselineCandidateDigest,nativeRebaselinePreparationDigest,
    reserveExpiredRebaselineAttempt,RebaselineStageDenied} from './rebaseline-candidate-authority.ts';
import {createRebaselineSourceProvisioning,verifyFinalizedRebaselineSourcePackage} from './rebaseline-source-provisioning.ts';
import type {RebaselineCurrentReader,SignedRebaselineApproval} from './rebaseline-approval.ts';
import {createKeyEnvelopeRegistry,envelopeReplicaRef} from './key-envelope-registry.ts';
import {createRebaselineEnvelopeReplica} from './key-envelope-storage.ts';
import type {EnvelopeScope} from './key-envelope-registry.ts';
import {createJoinR2RestorePolicy,verifyJoinRestoreSignature} from './join-r2-restore-policy.ts';
import {signRebaselineActivation,verifyRebaselineActivation} from './rebaseline-activation.ts';
import type {SignedRebaselineActivation,RebaselineActivationBody} from './rebaseline-activation.ts';
import {signRebaselineValidationPermit,verifyRebaselineDetachedReport,verifyDetachedValidation,
    rebaselineValidationPermitSHA256,rebaselineDetachedValidationSHA256,rebaselineValidationAudience,
    rebaselineDetachedAudience,rebaselineDetachedDomain} from './rebaseline-validation.ts';
import type {SignedRebaselineValidationPermit,SignedRebaselineDetachedValidation,RebaselineDetachedBody} from './rebaseline-validation.ts';
import {deviceProofInput,verifyDeviceProof,SYNC_PROOF_PATH} from '../worker/src/device-proof.ts';
import type {ProgressDeps} from './chunk-progress.ts';
import {physicalDER,physicalLocalDomain as localDomain} from './physical-owner-contract.ts';
import type {JoinRestoreIntent,JoinRestoreProof} from './join-r2-restore-policy.ts';
import {rebaselineProposalSHA256,signRebaselineApproval,verifyRebaselineApproval,
    verifyCurrentRebaselineApproval,canAbandonUnsignedRebaseline} from './rebaseline-approval.ts';
import {createChunkProgress} from './chunk-progress.ts';
import {createPhysicalRuntime} from './physical-delta-runtime.ts';
import type {PhysicalRuntimeEnv} from './physical-delta-runtime.ts';
import {createPhysicalStorage} from './physical-delta-storage.ts';
import {physicalHex,physicalPolicyDomain,physicalSignatureText} from './physical-delta-policy.ts';
import {signPhysicalReceipt,verifyPhysicalReceipt,verifyHistoricalPhysicalRoot} from './physical-delta-signer.ts';
import {signChunkClaims} from './chunk-receipt-signer.ts';
import {privatePhysicalDeltaHTTP} from './physical-delta-http.ts';
import {canonicalPhysicalChain,orderedPhysicalRPCChain,physicalReceiptBody,parsePhysicalManifest,createPhysicalAuthority} from './physical-delta-authority.ts';
import type {PhysicalChain} from './physical-delta-authority.ts';
import type {PhysicalDeltaRPC} from './physical-delta-http.ts';
import {STREAM_FORMAT} from './stream-multipart.ts';
import {CHUNK_BYTES} from './bounded-chunk.ts';
const workspace='lab',node='kilo',graph='a'.repeat(64),recovery='b'.repeat(64);
const sourceEnvelopeBody=new Uint8Array(1024).fill(3),deltaEnvelopeBody=new Uint8Array(1024).fill(4),
  workspaceEnvelopeBody=new Uint8Array(1024).fill(5),newLocalBody=new Uint8Array(1024).fill(6),newWorkspaceBody=
  new Uint8Array(1024).fill(7),newDeltaBody=new Uint8Array(1024).fill(8);
const envelopeHash=(b:Uint8Array)=>createHash('sha256').update(b).digest('hex'),snapshotEnvelope=
  envelopeHash(sourceEnvelopeBody),deltaEnvelope=envelopeHash(deltaEnvelopeBody);
const sha=physicalHex;
const enc=new TextEncoder();
// Model object-valued results and arguments crossing private RPC boundaries.
function reordered<T extends object>(v:T):T {return Object.fromEntries(Object.entries(v).reverse()) as T;}
function storeFixture(){
  const db=new DatabaseSync(':memory:');db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
  const store:any={atomic(fn:any){db.exec('BEGIN IMMEDIATE');try{const v=fn(store);db.exec('COMMIT');return v;}catch(e){db.exec('ROLLBACK');throw e;}},get(k:string){const r=db.prepare('SELECT v FROM state WHERE k=?').get(k) as any;return r?JSON.parse(r.v):undefined;},put(k:string,v:any){db.prepare('INSERT OR REPLACE INTO state VALUES(?,?)').run(k,JSON.stringify(v));},remove(k:string){db.prepare('DELETE FROM state WHERE k=?').run(k);},list(p:string,l:number){return db.prepare('SELECT k,v FROM state WHERE substr(k,1,?)=? LIMIT ?').all(p.length,p,l).map((v:any)=>[v.k,JSON.parse(v.v)])}};
  return {db,store};
}
test('expired owner-row and per-prior-root counters fail closed on malformed scope and units',()=>{
  const {db,store}=storeFixture();
  try{
    const now=Math.floor(Date.now()/1000),op='a'.repeat(64),proposal='b'.repeat(64),
      ownerKey='owner-policy:rebaseline-operation:'+op;
    assert.equal(canAbandonUnsignedRebaseline(store,op,undefined,now),true);
    assert.equal(canAbandonUnsignedRebaseline(store,op,undefined,now*1000),false);
    assert.equal(canAbandonUnsignedRebaseline(store,op,'bad-digest',now),false);
    const row={proposalSHA256:proposal,intentDigest:'A'.repeat(43),actor:'fixture',jwtDigest:'c'.repeat(64),
      nonce:'B'.repeat(43),expiresAt:(now+1)*1000,phase:'challenge'};
    store.put(ownerKey,row);
    assert.equal(canAbandonUnsignedRebaseline(store,op,proposal,now),false);
    store.put(ownerKey,{...row,expiresAt:now*1000});
    assert.equal(canAbandonUnsignedRebaseline(store,op,proposal,now),true);
    assert.equal(canAbandonUnsignedRebaseline(store,op,proposal,now*1000),false);
    assert.equal(canAbandonUnsignedRebaseline(store,op,undefined,now),false);
    store.put(ownerKey,{...row,expiresAt:now*1000,proposalSHA256:'bad-digest'});
    assert.equal(canAbandonUnsignedRebaseline(store,op,'bad-digest',now),false);
    store.put(ownerKey,{...row,expiresAt:now*1000,phase:'consumed'});
    assert.equal(canAbandonUnsignedRebaseline(store,op,proposal,now),false);
    const first={workspace,sourceNode:node,priorPhysicalProvisionSHA256:'1'.repeat(64)},
      second={...first,priorPhysicalProvisionSHA256:'2'.repeat(64)};
    const key=(p:typeof first)=>'rebaseline:abandoned-count:'+JSON.stringify([p.workspace,p.sourceNode,p.priorPhysicalProvisionSHA256]);
    for(let i=0;i<4;i++)assert.equal(reserveExpiredRebaselineAttempt(store,first),true);
    assert.equal(reserveExpiredRebaselineAttempt(store,first),false);
    assert.equal(store.get(key(first)),4);
    assert.equal(store.get(key(second)),undefined);
    for(let i=0;i<4;i++)assert.equal(reserveExpiredRebaselineAttempt(store,second),true);
    assert.equal(reserveExpiredRebaselineAttempt(store,second),false);
    assert.equal(store.get(key(first)),4);
    assert.equal(store.get(key(second)),4);
  }finally{db.close();}
});

test('actual signed historical baseline, scoped owner config, machine proof, immutable receipt chain and authenticated replay',async()=>{
  const {db,store}=storeFixture(),envelopeStore=storeFixture();
  try{
    const signing=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
    const privateJWK=JSON.stringify(await crypto.subtle.exportKey('jwk',signing.privateKey));
    const owner=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
    const {kty,crv,x,y}=await crypto.subtle.exportKey('jwk',owner.publicKey);
    const ownerPin=JSON.stringify({kty,crv,x,y});
    let now=Date.now(),active=true,mirrored=true,deltaMirrored=true,wrongEnvelope=false,workspaceMirrored=true,validatorLive=true;
    const joinKey=await crypto.subtle.generateKey({name:"ECDSA",namedCurve:"P-256"},true,["sign","verify"]),
      joinJWK=JSON.stringify(await crypto.subtle.exportKey("jwk",joinKey.publicKey));
    const wsRecovery="1".repeat(64),wsEnvelope=envelopeHash(workspaceEnvelopeBody);
    const backing=new Map<string,Uint8Array>();let writes=0,lose=false;
    const b=new Uint8Array(1025).fill(9),policyBase={workspace,sender:node,receiver:node,dataset:'all',keyId:'snapshot',keyEpoch:1};
    const manifest={format:STREAM_FORMAT,workspace,sender:node,receiver:node,dataset:'all',snapshotId:'base',keyId:'snapshot',keyEpoch:1,generation:1,plainBytes:1024,cipherBytes:b.length,cipherSHA256:await sha(b),chunkSHA256s:[await sha(b)],graphId:graph,policyEpoch:1};
    const rawBaseline=JSON.stringify(manifest),baselineDigest=await sha(rawBaseline);
    let baseline:ReturnType<typeof createChunkProgress>,joinPolicy:ReturnType<typeof createJoinR2RestorePolicy>;
    let currentCandidate:RebaselineCurrentReader=async()=>null,fullReads=0,fenceReads=0,stagedMirror=true;
    let custodyCheck=async(_a:SignedRebaselineApproval)=>false,grantCheck=async(_a:RebaselineValidationAccess)=>false;
    type Activation=NonNullable<NonNullable<ProgressDeps['rebaseline']>['activation']>;
    let detachedCheck:Activation['readDetached']=async()=>null,provisionCheck:Activation['verifyProvision']=async()=>null;
    let activationSignCount=0,activationRecoverCount=0,signFailure:'before'|'after'|null=null,failFreezeOnce=false,failAfterRecovery=false;
    const signedDecisions=new Map<string,SignedRebaselineActivation>();
    // Actual separate private key-envelope registry with synthetic immutable
    // mirror evidence. No Cloudflare account/provider involved in this run.
    const envelopeRegistry=createKeyEnvelopeRegistry({store:envelopeStore.store,workspaceRecoveryFingerprint:
        wsRecovery,now:()=>now,authenticate:async(w,n,intent,cred)=>w===workspace&&n===node&&intent===cred,live:async(w,
        n)=>active&&w===workspace&&(n===node||n==='old-recipient'||(validatorLive&&n==='recipient')),
        verifyCurrentRebaselineApproval:raw=>verifyCurrentRebaselineApproval(raw,workspace,owner.publicKey,
        Math.floor(now/1000),async(...args)=>{fullReads++;
          return currentCandidate(...args);
          }),verifyRebaselineReplica:async(a,s)=>stagedMirror&&await stagedReplica.verify(a,s),verifyRebaselineActivation:
        (raw,a)=>verifyRebaselineActivation(raw,a,signing.publicKey,Math.floor(now/1000),async receipt=>baseline.durableActivation(receipt))});
    const oldLocal:EnvelopeScope={purpose:'snapshot',workspace,dataset:'all',sender:node,receiver:node,keyId:
        'snapshot',keyEpoch:1,recoveryFingerprint:recovery,envelopeSHA256:snapshotEnvelope},oldWorkspace:EnvelopeScope={
        ...oldLocal,purpose:'workspace-recovery',receiver:'workspace-recovery',recoveryFingerprint:wsRecovery,
        envelopeSHA256:wsEnvelope},oldDelta:EnvelopeScope={...oldLocal,purpose:'delta',dataset:'sqlite-db',keyId:'delta',
        envelopeSHA256:deltaEnvelope};
    const envProof=(scope:EnvelopeScope)=>JSON.stringify({action:'store_key_envelope',workspace,actor_node:node,
        purpose:scope.purpose,dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:
        scope.keyEpoch,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
    const mirrors=new Map<string,Uint8Array>(),chunkObjects=new Map<string,Uint8Array>(),contentObjects=new Map<string,Uint8Array>();
    let chunkWrites=0,loseChunk=false,revokeEnvelopeDuringPhase=false,revokeEnvelopeDuringRead=false;
    const oldDeltaPolicyKey='key-envelope:policy:'+JSON.stringify(['delta',workspace,'sqlite-db',node,node]);
    for(const [scope,bytes] of [[oldLocal,sourceEnvelopeBody],[oldWorkspace,workspaceEnvelopeBody],[oldDelta,
      deltaEnvelopeBody]] as const){envelopeRegistry.setPolicy(scope,true,0);
        await envelopeRegistry.publish(scope,bytes,envProof(scope));
        mirrors.set(await envelopeReplicaRef(scope),bytes.slice());}
    // Shared real private Storage helper exercised against bounded synthetic
    // immutable provider. Independent Workerd fixture covers native R2 API.
    const mirrorMetadata=new Map<string,Record<string,string>>();
    const immutable={put:async(ref:string,bytes:Uint8Array,options:any)=>{
          assert.equal(options.onlyIf.get('If-None-Match'),'*');
          assert.equal(options.sha256,await sha(bytes));
          if(mirrors.has(ref))return null;
          mirrors.set(ref,bytes.slice());
          mirrorMetadata.set(ref,options.customMetadata);
          return {};
          },get:async(ref:string)=>{const bytes=mirrors.get(ref);
          if(!bytes)return null;
          return {key:ref,size:bytes.length,customMetadata:mirrorMetadata.get(ref),body:new ReadableStream<Uint8Array>({
              start(controller){controller.enqueue(bytes.slice());
              controller.close();
              }})};
          }} as any;
    const stagedReplica=createRebaselineEnvelopeReplica(immutable,(a,s)=>envelopeRegistry.rebaselineCommitted(a,s));
    const oldReplicaReads:Record<EnvelopeScope["purpose"],number>={snapshot:0,"workspace-recovery":0,delta:0};
    const verifyOldMirror=async(scope:EnvelopeScope)=>{oldReplicaReads[scope.purpose]++;
        const bytes=mirrors.get(await envelopeReplicaRef(scope));
        return !!bytes&&await envelopeRegistry.committed(scope)&&await sha(bytes)===scope.envelopeSHA256&&await envelopeRegistry.committed(scope);
        };
    let baselineLiveReads=0,baselineResolveBlocked=false,baselineLiveBlocked=false;
    let detailedMirror:import('./key-envelope-contract.ts').EnvelopeReplicaDiagnostic|null=null,throwDetailedMirror=false;
    let afterBaselineLive:(()=>void)|undefined;
    baseline=createChunkProgress({store,productionGraphId:graph,now:()=>now,
      authenticate:async(_w,n,i,c)=>n===node&&i===c,live:async(w,n)=>{
        baselineLiveReads++;
        afterBaselineLive?.();
        return !baselineLiveBlocked&&active&&w===workspace&&(n===node||
        n==='old-recipient'||(validatorLive&&n==='recipient'));},
      resolveEnvelope:q=>baselineResolveBlocked?Promise.resolve(null):envelopeRegistry.resolveCommitted(q),
      verifyPhysicalReplica:async s=>mirrored&&await verifyOldMirror(s),
      verifyPhysicalReplicaDiagnostic:async()=>{if(throwDetailedMirror)throw Error('synthetic private provider exception');return detailedMirror;},workspaceRecoveryEnabled:true,
        verifyWorkspaceReplica:async s=>workspaceMirrored&&await verifyOldMirror(s),
      transfer:async(op,e,lease,body)=>{await baseline.authorizeLease(lease,e,op);
          const k=String(e.manifestSHA256)+':'+String(e.index);
          if(op==='stage'){if(!body)throw Error('missing');
            if(!chunkObjects.has(k)){const shared=contentObjects.get(String(e.chunkSHA256))??body.slice();
              contentObjects.set(String(e.chunkSHA256),shared);
              chunkObjects.set(k,shared);
              chunkWrites++;
              }}if(!chunkObjects.has(k))throw Error('missing');
          if(op==='stage'&&loseChunk){loseChunk=false;
            throw Error('lost chunk ACK');
            }if(op==='stage'&&revokeEnvelopeDuringPhase){revokeEnvelopeDuringPhase=false;
            envelopeRegistry.setPolicy(oldDelta,false,1);
            }await baseline.authorizeLease(lease,e,op);
          return {scope:e,verified:op==='verify'};
          },
      read:async(e,lease)=>{await baseline.authorizeLease(lease,e,'read');
          const body=chunkObjects.get(String(e.manifestSHA256)+':'+String(e.index));
          if(!body)throw Error('missing');
          if(revokeEnvelopeDuringRead){revokeEnvelopeDuringRead=false;
            envelopeRegistry.setPolicy(oldDelta,false,1);
            }return body.slice();
          },
      joinRestore:{authorize:async(proof,credential)=>{const a=await joinPolicy.authorize(proof,credential);
            if(!a.envelopeDigest)throw Error('missing');
            return {intent:a.intent,envelopeDigest:a.envelopeDigest};
            },revalidate:a=>joinPolicy.revalidate(a)},
      rebaseline:{workspace,ownerPin:owner.publicKey,current:async(...args)=>{fullReads++;
            return currentCandidate(...args);
            },resolveCommitted:(a,q)=>envelopeRegistry.resolveRebaselineCommitted(a,q),verifyReplica:async(a,s)=>stagedMirror&&
          await stagedReplica.verify(a,s),checkEnvelopeFence:async a=>{fenceReads++;
            return envelopeRegistry.rebaselineStageFence(a);
            },verifySourceCustody:a=>custodyCheck(a),verifyHistoricalReceipt:r=>verifyHistoricalPhysicalRoot(r,privateJWK),
          validation:{revalidate:a=>grantCheck(a)},activation:{receiptPin:signing.publicKey,
        verifyFreeze:async(a,d)=>{if(failFreezeOnce){failFreezeOnce=false;
              return false;
              }return envelopeRegistry.rebaselineActivationFence(a,d);
            },freezeRecorded:async(a,d)=>envelopeRegistry.rebaselineFreezeRecorded(a,d),readDetached:(...args)=>
          detachedCheck(...args),verifyProvision:(...args)=>provisionCheck(...args),
        signReserved:async(body,a)=>{activationSignCount++;
            if(signFailure==='before'){signFailure=null;
              throw Error('simulated interrupted signing before result');
              }const r=await signRebaselineActivation(body,a,signing.privateKey,Math.floor(now/1000),async b=>
            baseline.preparedMatches(b));
            signedDecisions.set(JSON.stringify(body),r);
            if(signFailure==='after'){signFailure=null;
              throw Error('simulated lost signed result ACK');
              }return r;
            },
        recoverSignature:async body=>{activationRecoverCount++;
            if(failAfterRecovery){failAfterRecovery=false;
              failFreezeOnce=true;
              }return signedDecisions.get(JSON.stringify(body))??null;
            },
        envelopesSettled:(a,r)=>envelopeRegistry.rebaselineSettlementVerified(a,r),
        validatorLive:async a=>validatorLive&&a.proposal.validator.nodeId==='recipient'&&
          a.proposal.validator.proofFingerprint===validator.proofFingerprint&&
          a.proposal.validator.recoveryFingerprint===validator.recoveryFingerprint,
        archivedEnvelopeEvidence:async(i,s,sig,r)=>await verifyJoinRestoreSignature(i,sig,workspace,graph,joinJWK,
          now)&&await envelopeRegistry.archivedEnvelopeEvidence(i,s,r)
      }},
      sign:c=>signChunkClaims(c,signing.privateKey,Math.floor(now/1000))
    });
    const oldProof=(action:string,index?:number)=>JSON.stringify({action,workspace,actor_node:node,manifestSHA256:baselineDigest,...(index===undefined?{}:{index,chunkSHA256:manifest.chunkSHA256s[index]})});
    baseline.setRule(policyBase,true,0);
    await baseline.begin(rawBaseline,baselineDigest,oldProof('begin'));
    await baseline.ensure(baselineDigest,0,manifest.chunkSHA256s[0],oldProof('ensure',0),b);
    const root=await baseline.commit(baselineDigest,oldProof('commit'));
    assert.equal(await verifyHistoricalPhysicalRoot(root,privateJWK),true);
    now+=901_000;
    // Renewing normal read authorization does not destroy exact historical root.
    await baseline.renewReceipt(rawBaseline,baselineDigest,oldProof('renew_receipt'));
    const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',keyEpoch:1,graphId:graph,rootReceiptSHA256:await sha(JSON.stringify(root)),policyEpoch:1};
    const p={chain,baselineManifestSHA256:baselineDigest,baselineKeyId:'snapshot',baselineKeyEpoch:1,
        baselinePolicyEpoch:1,recoveryFingerprint:recovery,baselineEnvelopeSHA256:snapshotEnvelope,deltaEnvelopeSHA256:
        deltaEnvelope,maxCipherBytes:1024,issuedAt:Math.floor(Date.now()/1000)-10,expiresAt:Math.floor(Date.now()/1000)+28800};
    const signed=async(policy:typeof p)=>physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},owner.privateKey,enc.encode(physicalPolicyDomain+JSON.stringify(policy)))));
    let runtime:ReturnType<typeof createPhysicalRuntime>;
    const storage=createPhysicalStorage({
      put:async(key,bytes)=>{if(!backing.has(key)){backing.set(key,Uint8Array.from(bytes));writes++;}if(lose){lose=false;throw Error('lost storage ACK');}},
      get:async key=>{const bytes=backing.get(key);return bytes?{size:bytes.length,arrayBuffer:async()=>Uint8Array.from(bytes).buffer}:null;}
    },graph,(...args)=>runtime.authorizePhysicalStorage(...args));
    const seen=new Set<number>();
    let rootChecks=0;
    const env:PhysicalRuntimeEnv={
      WORKSPACE_ID:workspace,SYNC_AUTHORITY_GRAPH_ID:graph,SYNC_AUTHORITY_STATUS_MODE:'production',PHYSICAL_DELTA_ENABLED:'true',
      PHYSICAL_DELTA_POLICY_PUBLIC_JWK:ownerPin,KEY_ENVELOPE_POLICY_MANAGER:{initialApproved:async()=>true},
      SYNC_NODE_IDENTITY:{
        authenticateIntent:async(w,n,t,s,proof,i)=>{if(w!==workspace||n!==node||t!==i||proof!=='A'.repeat(86)||seen.has(Number(s)))return null;seen.add(Number(s));return {workspace:w,nodeId:n};},
        isProofRegisteredAndNotRevoked:async(w,n)=>active&&w===workspace&&n===node,
      },
      KEY_ENVELOPE_READINESS:{resolveCommitted:async q=>wrongEnvelope?reordered({...q,recoveryFingerprint:recovery,
            envelopeSHA256:snapshotEnvelope}):envelopeRegistry.resolveCommitted(q),verifyReplica:async s=>deltaMirrored&&await verifyOldMirror(s)},
      PHYSICAL_DELTA_STORAGE:{put:async (...args)=>reordered(await storage.put(...args)),read:storage.read},PHYSICAL_DELTA_SIGNER:{sign:body=>signPhysicalReceipt(body,privateJWK),verify:(body,s)=>verifyPhysicalReceipt(body,s,privateJWK),verifyRoot:r=>{rootChecks++;return verifyHistoricalPhysicalRoot(r,privateJWK);}}
    };
    runtime=createPhysicalRuntime(env,store,q=>baseline.physicalBaselineEvidence(q),(q,observe)=>baseline.rebaselineBaselineEvidence(q,observe));
    const rebaselineCurrent=()=>runtime.rebaselineCurrent(chain);
    const rpc:PhysicalDeltaRPC={
      initialize:async(c,credential)=>reordered(await runtime.ensureInitialized(reordered(c),credential)),
      status:async(c,credential)=>reordered(await runtime.status(reordered(c),credential)),
      receipt:async(raw,credential)=>{const r=await runtime.getReceipt(raw,credential);return r&&reordered(r);},
      publish:async(...args)=>reordered(await runtime.publish(...args)),
      next:async(c,generation,credential)=>{
        const r=await runtime.next(reordered(c),generation,credential);
        return r&&reordered({...r,receipt:reordered(r.receipt)});
      },
      read:runtime.download
    };
    const http=privatePhysicalDeltaHTTP('https://machine.test/v1/physical-delta',rpc,workspace);
    let sequence=0;
    async function call(op:string,raw:string,bytes?:Uint8Array,actor=node,rollbackProof=false){
      const action=op==='initialize'?'initialize_physical_delta':op==='status'?'physical_delta_status':op==='next'?'physical_delta_next':op==='read'?'physical_delta_read':op;
      const intent=JSON.stringify({action,workspace,actor_node:actor,manifestSHA256:await sha(raw)});
      const to64=(v:string)=>Buffer.from(v).toString('base64url');
      const cred={nodeId:actor,token:intent,sequence:rollbackProof?sequence:++sequence,proof:'A'.repeat(86)};
      const body=bytes??enc.encode(raw);
      return http(new Request('https://machine.test/v1/physical-delta/'+op,{method:op==='publish'?'PUT':'POST',headers:{'content-type':bytes?'application/octet-stream':'application/json','content-length':String(body.length),'Wick-Physical-Intent':to64(intent),'Wick-Physical-Credential':to64(JSON.stringify(cred)),...(bytes?{'Wick-Physical-Manifest':to64(raw)}:{})},body}));
    }
    const rawChain=JSON.stringify(chain),wrong={...p,chain:{...chain,rootReceiptSHA256:'f'.repeat(64)}};
    assert.equal(await runtime.installPhysicalPolicy(wrong,await signed(wrong)),false);
    assert.equal((await call('initialize',rawChain)).status,403);
    assert.equal(await runtime.eligiblePhysicalPolicy(p),true);
    assert.equal(await runtime.installPhysicalPolicy(p,'A'.repeat(86)),false);
    assert.equal(await runtime.installPhysicalPolicy(p,await signed(p)),true);
    assert.equal(await runtime.installPhysicalPolicy(p,await signed(p)),true);
    mirrored=false;assert.equal((await call('initialize',rawChain)).status,403);mirrored=true;
    deltaMirrored=false;assert.equal((await call('initialize',rawChain)).status,403);deltaMirrored=true;
    wrongEnvelope=true;assert.equal((await call('initialize',rawChain)).status,403);wrongEnvelope=false;
    rootChecks=0;
    const initialized=await call('initialize',rawChain);assert.equal(initialized.status,200);
    assert.equal(rootChecks,1,"initialize must perform one complete fresh root/current graph check");
    const expectedRoot=JSON.stringify({generation:1,receiptSHA256:chain.rootReceiptSHA256});
    assert.equal(await initialized.text(),expectedRoot);
    baselineLiveReads=0;
    assert.equal(await (await call('status',rawChain)).text(),expectedRoot);
    assert.equal(rootChecks,2);
    assert.equal(baselineLiveReads,1,'same-node root liveness is one read; provider and delta fences still run independently');
    assert.equal(await (await call('initialize',rawChain)).text(),expectedRoot);
    assert.equal(rootChecks,3,'idempotent existing root still rechecks fresh evidence once');
    assert.equal((await call('initialize',rawChain,undefined,node,true)).status,403);
    assert.equal(rootChecks,3,'replayed proof must not reach root check');
    const priorState=db.prepare("SELECT k,v FROM state ORDER BY k").all();
    // Granular diagnostic observations must describe the precise rejection
    // without returning raw scope, receipt, envelope or provider error.
    const rootStage=async(policy:typeof p,expected:import("./rebaseline-owner-view.ts").RebaselineBlockedStage)=>{
      let observed:import("./rebaseline-owner-view.ts").RebaselineBlockedStage="old-root";
      await assert.rejects(baseline.rebaselineBaselineEvidence(policy,value=>{observed=value;}));
      assert.equal(observed,expected);
    };
    const baselineKey="chunk:manifest:"+baselineDigest;
    const baselineRow=store.get(baselineKey);
    const heads=store.list("chunk:verified-head:",16);
    assert.equal(heads.length,1);
    const [headKey,headValue]=heads[0];
    await rootStage({...p,baselineManifestSHA256:"f".repeat(64)},"old-root-row");
    await rootStage({...p,baselineKeyId:"different"},"old-root-row");
    try{store.remove(headKey);await rootStage(p,"old-root-head");}finally{store.put(headKey,headValue);}
    await rootStage({...p,chain:{...chain,rootReceiptSHA256:"f".repeat(64)}},"old-root-receipt");
    try{baselineResolveBlocked=true;await rootStage(p,"old-root-envelope");}finally{baselineResolveBlocked=false;}
    try{mirrored=false;await rootStage(p,"old-root-mirror");}finally{mirrored=true;}
    const beforeDiagnostic=oldReplicaReads.snapshot;
    try{
      detailedMirror={verified:false,stage:"old-root-mirror-provider-body"};
      await rootStage(p,"old-root-mirror-provider-body");
      assert.equal(oldReplicaReads.snapshot,beforeDiagnostic,"failure never retries generic provider verification");
      throwDetailedMirror=true;
      await rootStage(p,"old-root-mirror-readiness-rpc");
      assert.equal(oldReplicaReads.snapshot,beforeDiagnostic);
    }finally{detailedMirror=null;throwDetailedMirror=false;}

    try{baselineLiveBlocked=true;await rootStage(p,"old-root-live");}finally{baselineLiveBlocked=false;}
    // Simulate a changed exact durable head only after the remote live check.
    try{
      afterBaselineLive=()=>store.remove(headKey);
      await rootStage(p,"old-root-recheck");
    }finally{afterBaselineLive=undefined;store.put(headKey,headValue);}
    assert.deepEqual(store.get(baselineKey),baselineRow);
    assert.deepEqual(db.prepare("SELECT k,v FROM state ORDER BY k").all(),priorState);
    const beforeReplicaReads={...oldReplicaReads};
    const current=await rebaselineCurrent();
    assert.deepEqual(Object.fromEntries(Object.entries(oldReplicaReads).map(([purpose,count])=>
      [purpose,count-beforeReplicaReads[purpose as EnvelopeScope["purpose"]]])),
      {snapshot:2,"workspace-recovery":2,delta:2},
      "private rebaseline requires two fresh complete proof passes, not repeated full head traversals");
    const beforeRace=db.prepare("SELECT k,v FROM state ORDER BY k").all();
    // Deny a source revoked after first complete proof, before second delta
    // replica authorization. No previous successful evidence can authorize.
    let headChecks=0;
    try{
      await assert.rejects(runtime.rebaselineCurrent(chain,stage=>{
        if(stage==="physical-head"&&++headChecks===3)active=false;
      }));
      assert.equal(headChecks,3);
    }finally{active=true;}
    // Deny lost mirror during second complete proof, not just before it.
    headChecks=0;
    try{
      await assert.rejects(runtime.rebaselineCurrent(chain,stage=>{
        if(stage==="physical-head"&&++headChecks===3)workspaceMirrored=false;
      }));
      assert.equal(headChecks,3);
    }finally{workspaceMirrored=true;}
    assert.deepEqual(db.prepare("SELECT k,v FROM state ORDER BY k").all(),beforeRace);

    assert.deepEqual(current.head,{generation:1,receiptSHA256:chain.rootReceiptSHA256});
    assert.notEqual(current.baselineCurrentReceiptSHA256,chain.rootReceiptSHA256);
    assert.equal(current.workspaceRecoveryFingerprint,wsRecovery);
      assert.equal(current.workspaceRecoveryEnvelopeSHA256,wsEnvelope);
    assert.deepEqual(db.prepare("SELECT k,v FROM state ORDER BY k").all(),priorState);
    workspaceMirrored=false;
      await assert.rejects(rebaselineCurrent());
      workspaceMirrored=true;
    deltaMirrored=false;
      await assert.rejects(rebaselineCurrent());
      deltaMirrored=true;
    await assert.rejects(runtime.rebaselineCurrent({...chain,rootReceiptSHA256:"f".repeat(64)}));
    // Actual retained owner signatures are independently checked against a
    // pinned owner key and the exact real registry evidence above. Seed only
    // synthetic already-retained owner rows, never a production store.
    const signingJWK=await crypto.subtle.exportKey("jwk",signing.publicKey);
    const ownerFP=await authDigest(JSON.stringify({crv,kty,x,y})),receiptFP=await authDigest(JSON.stringify({crv:
        signingJWK.crv,kty:signingJWK.kty,x:signingJWK.x,y:signingJWK.y})),sec=Math.floor(Date.now()/1000)-5;
    const trust={format:"wick-control-plane-baseline-trust-v1",workspace,node_id:node,owner_fingerprint:ownerFP,
        graph_id:graph,receipt_fingerprint:receiptFP,receipt_public_path:"/protected/receipt.der",recovery_fingerprint:
        recovery,recovery_private_path:"/custody/recovery.key",issued_at:sec,expires_at:sec+25200,request_interval_millis:
        4000,custody_mode:"same-node-local",local_loss_accepted:true};
    const source={format:"wick-control-plane-local-baseline-policy-v1",workspace,node_id:node,revision:"first",
        issued_at:sec,expires_at:sec+25200,allow_backup:true,allow_restore:true,capture:{Source:"/source/wick.sqlite",
          Scratch:"/scratch/backup",SpoolPath:"/spool/backup.bin",Scope:{Workspace:workspace,Sender:node,Receiver:node,
            SnapshotID:"base",Dataset:"all",KeyID:"snapshot",PlainBytes:0},Generation:1,KeyEpoch:1,GraphID:graph,PolicyEpoch:1,
          ExpectedSchema:"3".repeat(64),MaxPlainBytes:192<<20,SpoolQuotaBytes:200<<20,ScratchQuotaBytes:210<<20},
        wrapped_key_ref:"key-ref",recovery_fingerprint:recovery,receipt_fingerprint:receiptFP,transport_endpoint:
        "https://device.example.test/v1/chunks",restore_cipher_dir:"/restore/bytes",recovery_target:"/recovery/target",
        graph_id:graph,remote_policy_epoch:1,envelope_sha256:snapshotEnvelope,source_device:1,source_inode:2,custody_mode:
        "same-node-local",local_loss_accepted:true};
    const signDER=(domain:string,v:unknown)=>nodeSign('sha256',Buffer.from(domain+JSON.stringify(v)),
      KeyObject.from(owner.privateKey)).toString('base64');
    const trustSig=signDER("wick/control-plane/baseline-trust/v1\0",trust),sourceSig=
      signDER("wick/control-plane-local-baseline-policy/v1\0",source);
    const ownerPubDER=Buffer.from(await crypto.subtle.exportKey('spki',owner.publicKey) as ArrayBuffer).toString('base64');
    const localPolicy=canonicalPhysicalOwnerProposal({trust,trust_signature:trustSig,source_signature:sourceSig,
        policy:{format:"wick-control-plane-physical-provisioning-v1",remote:p,source,receipt_public_path:
          trust.receipt_public_path,local_wrapped_sha256:"4".repeat(64),journal_dir:"/state/physical-chain",
          max_changed_bytes:512,request_interval_millis:4000}},workspace,Math.floor(Date.now()/1000));
    const pd=await physicalProposalDigest(localPolicy),storedRemote=
      store.get('physical:policy:'+JSON.stringify([workspace,'sqlite-db',node,node]));
    const local={format:localPolicy.policy.format,remote:p,remote_signature:storedRemote.signature,source,
        receipt_public_path:trust.receipt_public_path,local_wrapped_sha256:localPolicy.policy.local_wrapped_sha256,
        journal_dir:localPolicy.policy.journal_dir,max_changed_bytes:512,request_interval_millis:4000};
    const provisioning=JSON.stringify({owner_public_der:ownerPubDER,policy:local,signature:signDER(physicalLocalDomain,local)});
    const baselineSigned={trust:JSON.stringify({trust,signature:trustSig}),policy:JSON.stringify({policy:source,
          signature:sourceSig}),owner_public_der:ownerPubDER};
    const physicalPrepared={proposalSHA256:pd,workspace,actor_node:node,provisioning};
    const setupKey='owner-policy:initial-setup:'+node,physicalKey='owner-policy:physical:'+pd;
    store.put(setupKey,{workspace,node,blocked:false,envelopeApproved:true,scopeApproved:true,signed:baselineSigned});
    store.put('owner-policy:physical-device:'+node,pd);
    store.put(physicalKey,{workspace,node,digest:pd,installed:true,consumed:true,policyExpiresAt:p.expiresAt*1000,
        prepared:physicalPrepared});
    const ownerState=createLegacyOwnerPolicyStepUp(store,{WORKSPACE_ID:workspace,PHYSICAL_DELTA_OWNER_ENABLED:'true'} as any);
    const sourcePin={node_id:node,graph_id:graph,receipt_fingerprint:receiptFP,recovery_fingerprint:recovery,
        receipt_public_path:trust.receipt_public_path,recovery_private_path:trust.recovery_private_path,transport_endpoint:
        source.transport_endpoint,source_device:1,source_inode:2,source_uid:0,source:source.capture.Source,scratch:
        source.capture.Scratch,spool_path:source.capture.SpoolPath,expected_schema:source.capture.ExpectedSchema,key_id:
        'snapshot',wrapped_key_ref:'key-ref',restore_cipher_dir:source.restore_cipher_dir,recovery_target:
        source.recovery_target,custody_mode:'same-node-local',local_loss_accepted:true,max_plain_bytes:192<<20,
        max_spool_quota_bytes:200<<20,max_scratch_quota_bytes:210<<20};
    const validatorKey=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']),
      validatorJWK=await crypto.subtle.exportKey('jwk',validatorKey.publicKey),validator={nodeId:'recipient',
        proofFingerprint:await authDigest(JSON.stringify({crv:validatorJWK.crv,kty:validatorJWK.kty,x:validatorJWK.x,y:
          validatorJWK.y})),recoveryFingerprint:'a'.repeat(64),mode:'detached-r2-restore-v1' as const};
    let candidateUse=false,candidateClock=Date.now(),recoveryCheckingReads=0;
    let configuredTargetSchema: string|undefined = "9".repeat(64);
    assert.notEqual(configuredTargetSchema,source.capture.ExpectedSchema);
    let candidateAuto=false,candidateNeverActivated:undefined|((op:string,digest:string)=>Promise<boolean>);
    const candidate=createRebaselineCandidateAuthority({store,workspace,graphId:graph,ownerPublicJWK:ownerPin,now:()=>candidateClock,
        get targetSchema(){return configuredTargetSchema;},get autoApprove(){return candidateAuto;},
        get signedNeverActivated(){return candidateNeverActivated;},
        ownerFingerprint:ownerFP,sourcePin:JSON.stringify(sourcePin),live:async(w,n)=>active&&w===workspace&&(n===node||
        (validatorLive&&n===validator.nodeId)),validatorIdentity:async(w,n,g)=>w===workspace&&n===node&&g===graph?
        validator:null,authenticate:async(w,n,intent,cred)=>{if(candidateUse||w!==workspace||n!==node||
          intent!==cred)return false;
          candidateUse=true;
          return true;
          },ownerPackages:async(w,n)=>{
            if(store.get('rebaseline:latest-source-stage')?.stage==='expired-recovery-checking')recoveryCheckingReads++;
            return ownerState.readRebaselineOwnerPackages(w,n);
          },current:async c=>{let stage:import("./rebaseline-owner-view.ts").RebaselineBlockedStage="physical-current";
          try{return await runtime.rebaselineCurrent(c,observed=>{stage=observed;});}
          catch{throw new RebaselineStageDenied(stage);}}});
    assert.deepEqual(await runtime.rebaselineCurrent(reordered(chain)),await runtime.rebaselineCurrent(chain));
    currentCandidate=candidate.current;
    const operationId='5'.repeat(64),native={preparation:{format:'wick-control-plane-rebaseline-preparation-v1',
          operationId,workspace,sourceNode:node,graphId:graph,priorManifestSHA256:baselineDigest,
          priorPhysicalProvisionSHA256:await sha(provisioning),priorChain:chain,priorHead:current.head,snapshotId:
          'rb-'+operationId,keyId:'rb-data-'+operationId,keyEpoch:2,policyEpoch:2,deltaKeyId:'rb-delta-'+operationId,
          deltaKeyEpoch:2,localRecoveryFingerprint:recovery,workspaceRecoveryFingerprint:wsRecovery,issuedAt:sec,expiresAt:
          sec+21600},localEnvelopeSHA256:envelopeHash(newLocalBody),workspaceEnvelopeSHA256:envelopeHash(newWorkspaceBody),
        deltaEnvelopeSHA256:envelopeHash(newDeltaBody),deltaLocalWrappedSHA256:'e'.repeat(64)};
    // Actual signed prior root: abandon only authenticated expired unsigned metadata.
    const expiredOp='6'.repeat(64);
    const expired={...native.preparation,operationId:expiredOp,snapshotId:'rb-'+expiredOp,
      keyId:'rb-data-'+expiredOp,deltaKeyId:'rb-delta-'+expiredOp,issuedAt:sec-100,expiresAt:sec-1};
    const recoveryProof=async(p:typeof expired)=>JSON.stringify({
      action:'recover_expired_rebaseline_preparation',workspace,actor_node:node,
      operationId:p.operationId,preparationSHA256:await nativeRebaselinePreparationDigest(p),
      priorPhysicalProvisionSHA256:p.priorPhysicalProvisionSHA256,expiresAt:p.expiresAt});
    assert.equal(await candidate.recoverExpired(native.preparation,await recoveryProof(native.preparation)),null);
    assert.equal(await candidate.recoverExpired(expired,'wrong-proof'),null);
    assert.equal(candidate.latestStage(node),undefined); // unverified proof cannot create a source observation
    const extra={...expired,unexpected:true};
    const inherited=Object.assign(Object.create({inherited:true}),expired);
    const nested={...expired,priorHead:Object.assign(Object.create({unexpected:true}),expired.priorHead)};
    const nestedExtra={...expired,priorChain:{...expired.priorChain,unexpected:true}};
    const ownProto=JSON.parse(JSON.stringify(expired).replace(/}$/,',"__proto__":{"unexpected":true}}'));
    for(const invalid of [extra,inherited,nested,nestedExtra,ownProto]){
      assert.equal(await candidate.recoverExpired(invalid,await recoveryProof(invalid)),null);
      assert.equal(candidate.latestStage(node),undefined);
    }
    const orphanOp='c'.repeat(64),orphanPrep={...expired,operationId:orphanOp,snapshotId:'rb-'+orphanOp,
      keyId:'rb-data-'+orphanOp,deltaKeyId:'rb-delta-'+orphanOp};
    const orphanKey='owner-policy:rebaseline-operation:'+orphanOp;
    const orphanRow={proposalSHA256:'e'.repeat(64),phase:'challenge',intentDigest:'A'.repeat(43),
      actor:'fixture',jwtDigest:'4'.repeat(64),nonce:'B'.repeat(43),expiresAt:(sec+600)*1000};
    store.put(orphanKey,orphanRow);
    const beforeOrphan=recoveryCheckingReads;
    assert.equal(await candidate.recoverExpired(orphanPrep,await recoveryProof(orphanPrep)),null);
    assert.equal(recoveryCheckingReads,beforeOrphan); // no expensive verification when owner row is live
    assert.deepEqual(store.get(orphanKey),orphanRow);
    assert.equal(store.get('rebaseline:abandoned-preparation:'+orphanOp),undefined);
    assert.equal(candidate.latestStage(node),'candidate-row-conflict');
    store.remove(orphanKey); // isolated synthetic fixture only
    candidateUse=false;
    const badPrior={...expired,priorPhysicalProvisionSHA256:'7'.repeat(64)};
    assert.equal(await candidate.recoverExpired(badPrior,await recoveryProof(badPrior)),null);
    const failedStage=store.get('rebaseline:latest-source-stage');
    assert.equal(failedStage?.stage,'prior-exact');
    candidateUse=false;
    assert.equal(await candidate.recoverExpired(expired,'wrong-proof'),null);
    assert.deepEqual(store.get('rebaseline:latest-source-stage'),failedStage);
    candidateUse=false;validatorLive=false;
    const readsBeforeRecovery=recoveryCheckingReads;
    const abandoned=await candidate.recoverExpired(expired,await recoveryProof(expired));
    assert.equal(recoveryCheckingReads-readsBeforeRecovery,2); // same two owner-package reads; no extra RPC
    assert.deepEqual(abandoned,{status:'expired-unsigned-abandoned',operationId:expiredOp,
      preparationSHA256:await nativeRebaselinePreparationDigest(expired)});
    assert.equal(candidate.latestStage(node),'expired-preparation-renewing');
    const observationClock=candidateClock;
    candidateClock+=(21600+1)*1000;
    assert.equal(candidate.latestStage(node),undefined); // bounded six-hour diagnostic lifetime
    candidateClock=observationClock;
    candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(expired,await recoveryProof(expired)),abandoned);
    validatorLive=true;candidateUse=false;
    const shortOp='7'.repeat(64),shortNative={...native,preparation:{...native.preparation,
      operationId:shortOp,snapshotId:'rb-'+shortOp,keyId:'rb-data-'+shortOp,
      deltaKeyId:'rb-delta-'+shortOp,expiresAt:sec+120}};
    const shortProof=JSON.stringify({action:'propose_rebaseline_candidate',workspace,actor_node:node,
      candidateSHA256:await nativeRebaselineCandidateDigest(shortNative)});
    const shortResult=await candidate.enroll(shortNative,shortProof);
    assert.ok(shortResult,candidate.latestStage(node));
    const ackIntent={action:'read_rebaseline_candidate_ack',workspace,actor_node:node,operationId:shortOp,
      preparationSHA256:await nativeRebaselinePreparationDigest(shortNative.preparation),
      priorPhysicalProvisionSHA256:shortNative.preparation.priorPhysicalProvisionSHA256,candidateSHA256:await nativeRebaselineCandidateDigest(shortNative)};
    const beforeAck=store.get('rebaseline:candidate:'+JSON.stringify([workspace,node])),beforeStage=store.get('rebaseline:latest-source-stage');
    candidateUse=false;assert.deepEqual(await candidate.lookupAck(ackIntent,JSON.stringify(ackIntent)),{status:'recorded-current',proposalSHA256:shortResult.proposalSHA256});
    for(const invalid of [{...ackIntent,candidateSHA256:'f'.repeat(64)},{...ackIntent,preparationSHA256:'f'.repeat(64)},{...ackIntent,priorPhysicalProvisionSHA256:'f'.repeat(64)},{...ackIntent,actor_node:'other'},{...ackIntent,extra:true}]){
      candidateUse=false;assert.equal(await candidate.lookupAck(invalid,JSON.stringify(invalid)),null);
    }
    candidateUse=false;assert.equal(await candidate.lookupAck(ackIntent,'wrong-proof'),null);
    candidateClock=(sec+121)*1000;candidateUse=false;
    assert.deepEqual(await candidate.lookupAck(ackIntent,JSON.stringify(ackIntent)),{status:'recorded-expired',proposalSHA256:shortResult.proposalSHA256});
    assert.deepEqual(store.get('rebaseline:candidate:'+JSON.stringify([workspace,node])),beforeAck);assert.deepEqual(store.get('rebaseline:latest-source-stage'),beforeStage);
    candidateUse=false;
    const conflictOp='d'.repeat(64),conflict={...expired,operationId:conflictOp,
      snapshotId:'rb-'+conflictOp,keyId:'rb-data-'+conflictOp,deltaKeyId:'rb-delta-'+conflictOp};
    assert.equal(await candidate.recoverExpired(conflict,await recoveryProof(conflict)),null);
    assert.equal(candidate.latestStage(node),'candidate-row-conflict');
    assert.deepEqual(await candidate.retainedReference(workspace,node,graph),
      {operationId:shortOp,sourceNode:node,proposalSHA256:shortResult.proposalSHA256});
    candidateUse=false;
    const ownerOp='owner-policy:rebaseline-operation:'+shortOp;
    const fakeChallenge={proposalSHA256:shortResult.proposalSHA256,phase:'consumed',
      intentDigest:'A'.repeat(43),actor:'fixture',jwtDigest:'4'.repeat(64),
      nonce:'B'.repeat(43),expiresAt:(sec+120)*1000};
    store.put(ownerOp,fakeChallenge);
    assert.deepEqual(await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation)),
      {status:'retained',operationId:shortOp,preparationSHA256:await nativeRebaselinePreparationDigest(shortNative.preparation),
        proposalSHA256:shortResult.proposalSHA256});
    assert.deepEqual(store.get(ownerOp),fakeChallenge);
    // Expired auto-signed approval whose activation never started: retained
    // unless auto mode AND independent never-activated evidence agree.
    const {rebaselineAutoActor}=await import('./rebaseline-approval.ts');
    const signedRow={proposalSHA256:shortResult.proposalSHA256,phase:'signed',actor:rebaselineAutoActor,
      intentDigest:'A'.repeat(43),jwtDigest:'4'.repeat(64),expiresAt:(sec+60)*1000,
      signed:{proposal:{operationId:shortOp,expiresAt:sec+120},witness:{proposalSHA256:shortResult.proposalSHA256}}};
    store.put(ownerOp,signedRow);
    const retained={status:'retained',operationId:shortOp,preparationSHA256:await nativeRebaselinePreparationDigest(shortNative.preparation),
        proposalSHA256:shortResult.proposalSHA256};
    candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation)),retained);
    candidateAuto=true;candidateNeverActivated=async()=>false;candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation)),retained);
    candidateNeverActivated=async(op,digest)=>op===shortOp&&digest===shortResult.proposalSHA256;
    store.put(ownerOp,{...signedRow,actor:'owner'});candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation)),retained,
      'an owner-signed approval is never released by this path');
    store.put(ownerOp,{...signedRow,signed:{...signedRow.signed,proposal:{operationId:shortOp,expiresAt:sec+600}}});candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation)),retained,
      'a signed approval that has not expired is never released');
    store.put(ownerOp,signedRow);
    candidateUse=false;
    const released=await candidate.recoverExpired(shortNative.preparation,await recoveryProof(shortNative.preparation));
    assert.equal(store.get<{released?:string}>('rebaseline:abandoned-preparation:'+shortOp)?.released,'expired-signed-never-activated');
    candidateAuto=false;candidateNeverActivated=undefined;
    assert.deepEqual(released,{status:'expired-unsigned-abandoned',operationId:shortOp,
      preparationSHA256:await nativeRebaselinePreparationDigest(shortNative.preparation),
      proposalSHA256:shortResult.proposalSHA256});
    assert.equal(await candidate.retainedReference(workspace,node,graph),null);
    assert.ok(store.get('rebaseline:abandoned-preparation:'+shortOp)?.candidate);
    candidateClock=Date.now();candidateUse=false;
    assert.equal(await candidate.enroll(shortNative,shortProof),null); // no resurrection even if clock moved
    assert.equal(candidate.latestStage(node),'candidate-row-conflict');
    // The source cannot grow abandoned metadata indefinitely; four exact
    // attempts per prior root, including the two above, are the bound.
    for(const [digit,allowed] of [['8',true],['9',true],['b',false]] as const){
      candidateUse=false;
      const op=digit.repeat(64),p={...expired,operationId:op,snapshotId:'rb-'+op,
        keyId:'rb-data-'+op,deltaKeyId:'rb-delta-'+op};
      const result=await candidate.recoverExpired(p,await recoveryProof(p));
      assert.equal(!!result,allowed);
    }
    // Exact exhausted source with an existing unsigned row: one owner passkey,
    // one atomic retirement and the deterministic final successor only.
    {
    const previousDiagnostic=store.get('rebaseline:latest-source-stage'),previousClock=candidateClock;
    const contOp='f'.repeat(64),contNative={...native,preparation:{...native.preparation,
      operationId:contOp,snapshotId:'rb-'+contOp,keyId:'rb-data-'+contOp,
      deltaKeyId:'rb-delta-'+contOp,expiresAt:sec+120}};
    const proofFor=async(c:typeof native)=>JSON.stringify({action:'propose_rebaseline_candidate',workspace,actor_node:node,
      candidateSHA256:await nativeRebaselineCandidateDigest(c)});
    candidateClock=sec*1000;candidateUse=false;
    const contCandidate=await candidate.enroll(contNative,await proofFor(contNative));
    assert.ok(contCandidate);
    candidateClock=(sec+121)*1000;
    const ref={operationId:contOp,sourceNode:node,proposalSHA256:contCandidate.proposalSHA256};
    assert.deepEqual(candidate.continuationReference(node),{ref,status:'authorization-required'});
    const scope=await candidate.continuationReview(ref);assert.ok(scope);
    const access=generateKeyPairSync('rsa',{modulusLength:2048}),co='https://gate.example.test',
      ct='https://team.cloudflareaccess.com',ca='continuation-owner',ce='owner@example.test';
    const header=Buffer.from(JSON.stringify({alg:'RS256',kid:'cont'})).toString('base64url'),
      claims=Buffer.from(JSON.stringify({iss:ct,sub:ca,email:ce,type:'app',aud:['fixture'],iat:sec,exp:sec+900})).toString('base64url'),
      body=header+'.'+claims,opProof={origin:co,jwt:body+'.'+nodeSign('RSA-SHA256',Buffer.from(body),access.privateKey).toString('base64url')};
    const cred=Buffer.alloc(32,7).toString('base64url'),challenge=Buffer.alloc(32,8).toString('base64url');
    const assertion={credentialId:cred,userHandle:null,clientDataJSON:cred,authenticatorData:Buffer.alloc(37).toString('base64url'),signature:cred};
    let pendingIntent:string|undefined,pendingNonce:string|undefined,passkeyConsumed=false;
    const ownerCont=createContinuationOwnerStepup({store,env:{WORKSPACE_ID:workspace,DASHBOARD_ORIGIN:co,ACCESS_TEAM_URL:ct,
      ACCESS_AUDIENCE:'fixture',ACCESS_OWNER_SUB:ca,LEGACY_GATE_OWNER_EMAIL:ce},now:()=>candidateClock,
      fetchKeys:async()=>[{...access.publicKey.export({format:'jwk'}),kid:'cont'}],resolve:candidate.continuationReview,
      stillCurrent:candidate.continuationStillCurrent,passkey:{
      beginMapping:async(i,n)=>{pendingIntent=i;pendingNonce=n;return {challenge,rpId:'gate.example.test',userVerification:'required',allowCredentials:[{type:'public-key',id:cred}]};},
      finishMapping:async(i,n,p,a)=>{if(passkeyConsumed||i!==pendingIntent||n!==pendingNonce||(p as typeof opProof).origin!==opProof.origin||(p as typeof opProof).jwt!==opProof.jwt||JSON.stringify(a)!==JSON.stringify(assertion))return false;passkeyConsumed=true;return true;}
    }});
    assert.equal(await ownerCont.begin({...ref,operationId:'0'.repeat(64)},opProof),null);
    assert.equal(await ownerCont.begin(ref,{...opProof,origin:'https://wrong.example.test'}),null);
    assert.ok(await ownerCont.begin(ref,opProof));
    assert.equal(await ownerCont.finish(ref,opProof,{...assertion,credentialId:challenge}),null);
    const grant=await ownerCont.finish(ref,opProof,assertion);assert.ok(grant);
    assert.equal(await ownerCont.finish(ref,opProof,assertion),null);
    assert.equal(await ownerCont.begin(ref,opProof),null);
    const grantHash=grant.continuationGrantSHA256,grantKey=continuationRootKey(scope);
    const continuationProof=async(g:string)=>JSON.stringify({action:'recover_rebaseline_continuation',workspace,actor_node:node,
      operationId:contOp,preparationSHA256:await nativeRebaselinePreparationDigest(contNative.preparation),
      priorPhysicalProvisionSHA256:contNative.preparation.priorPhysicalProvisionSHA256,expiresAt:contNative.preparation.expiresAt,
      continuationGrantSHA256:g});
    candidateUse=false;
    assert.equal(await candidate.recoverExpired(contNative.preparation,await continuationProof('0'.repeat(64)),'0'.repeat(64)),null);
    candidateUse=false;
    assert.equal(await candidate.recoverExpired(contNative.preparation,await recoveryProof(contNative.preparation)),null);
    assert.equal(store.get(grantKey).consumed,false);
    const liveClock=candidateClock;
    candidateClock=(grant.expiresAt+1)*1000;candidateUse=false;
    assert.equal(await candidate.recoverExpired(contNative.preparation,await continuationProof(grantHash),grantHash),null);
    assert.equal(store.get(grantKey).consumed,false);
    candidateClock=liveClock;
    // Ambiguous consumed owner row is retained, never spent into abandonment.
    const continuationOwnerKey='owner-policy:rebaseline-operation:'+contOp;
    store.put(continuationOwnerKey,{...fakeChallenge,proposalSHA256:scope.proposalSHA256});
    candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(contNative.preparation,await continuationProof(grantHash),grantHash),
      {status:'retained',operationId:contOp,preparationSHA256:scope.preparationSHA256,proposalSHA256:scope.proposalSHA256,
        continuationGrantSHA256:grantHash,continuationGrantExpiresAt:grant.expiresAt});
    assert.equal(store.get(grantKey).consumed,false);
    store.remove(continuationOwnerKey);
    candidateUse=false;
    const finalDisposition=await candidate.recoverExpired(contNative.preparation,await continuationProof(grantHash),grantHash);
    assert.deepEqual(finalDisposition,{status:'expired-unsigned-abandoned',operationId:contOp,preparationSHA256:scope.preparationSHA256,
      proposalSHA256:scope.proposalSHA256,continuationGrantSHA256:grantHash,continuationGrantExpiresAt:grant.expiresAt});
    assert.equal(store.get(grantKey).consumed,true);
    candidateUse=false;
    assert.deepEqual(await candidate.recoverExpired(contNative.preparation,await continuationProof(grantHash),grantHash),finalDisposition);
    const next=await sha('wick/control-plane-rebaseline-native-continuation/v1\0'+contOp+'\0'+scope.preparationSHA256+'\0'+grantHash);
    const nextNative={...native,preparation:{...native.preparation,operationId:next,snapshotId:'rb-'+next,
      keyId:'rb-data-'+next,deltaKeyId:'rb-delta-'+next,issuedAt:sec+121,expiresAt:sec+500}};
    candidateUse=false;
    assert.equal(await candidate.enroll(native,await proofFor(native)),null); // arbitrary successor denied
    candidateUse=false;
    assert.ok(await candidate.enroll(nextNative,await proofFor(nextNative)));
    assert.equal(store.get('rebaseline:abandoned-count:'+JSON.stringify([workspace,node,scope.priorPhysicalProvisionSHA256])),4);
    // Restore only separate synthetic continuation records to let the original
    // downstream activation fixture keep exercising its existing independent path.
    store.remove(grantKey);store.remove('rebaseline:candidate:'+JSON.stringify([workspace,node]));
    store.remove('rebaseline:abandoned-preparation:'+contOp);
    if(previousDiagnostic)store.put('rebaseline:latest-source-stage',previousDiagnostic);else store.remove('rebaseline:latest-source-stage');
    candidateClock=previousClock;
    }
    candidateUse=false;
    const candidateProof=JSON.stringify({action:'propose_rebaseline_candidate',workspace,actor_node:node,
        candidateSHA256:await nativeRebaselineCandidateDigest(native)});
    // Native wire remains strict; only lossless private transport may carry it.
    assert.equal(await candidate.enroll(reordered(native),candidateProof),null);
    assert.deepEqual(decodeRebaselineRPC(JSON.stringify(native),32768),native);
    assert.equal(await candidate.enroll(native,'wrong-proof'),null);
    assert.equal(candidate.latestStage(node),'candidate-row-conflict');
    workspaceMirrored=false;
    assert.equal(await candidate.enroll(native,candidateProof),null);
    assert.equal(candidate.latestStage(node),"workspace-replica");
    assert.equal(candidate.latestStage("another-node"),undefined);
    assert.equal(await candidate.enroll(native,'wrong-proof'),null);
    assert.equal(candidate.latestStage(node),"workspace-replica");
    // Only this synthetic fixture resets its consumed proof state to model
    // a fresh authenticated retry, never production replay.
    candidateUse=false;workspaceMirrored=true;
    // Authorized candidate enrollment stores only signed public metadata,
    // never old package, private key, credential or ciphertext.
    const proposed=await candidate.enroll(native,candidateProof);
      assert.ok(proposed);
    assert.equal(candidate.latestStage(node),undefined);
    const reviewed=await candidate.review(workspace,node,graph);
      assert.ok(reviewed);
    assert.equal(proposed.proposalSHA256,await rebaselineProposalSHA256(reviewed));
    assert.equal(reviewed.schemaSHA256,configuredTargetSchema);
    assert.notEqual(reviewed.schemaSHA256,sourcePin.expected_schema);
    const approvedTarget=configuredTargetSchema;
    for(const stale of ["",undefined,"8".repeat(64)]){
      configuredTargetSchema=stale;
      assert.equal(await candidate.current(workspace,node,graph),null);
    }
    configuredTargetSchema=approvedTarget;
    assert.equal((await candidate.current(workspace,node,graph))?.schemaSHA256,approvedTarget);
    assert.equal(reviewed.prior.baselinePolicySHA256,await sha(baselineSigned.policy));
    assert.equal(reviewed.prior.physicalPolicySHA256,await sha(provisioning));
    assert.equal(reviewed.prior.baselineRootReceiptSHA256,chain.rootReceiptSHA256);
    assert.equal(reviewed.prior.baselineCurrentReceiptSHA256,current.baselineCurrentReceiptSHA256);
    assert.equal((await candidate.current(workspace,node,graph))?.candidateProposalSHA256,proposed.proposalSHA256);
    assert.equal(await candidate.current(workspace,'other',graph),null);
      assert.equal(await candidate.enroll(native,candidateProof),null);
    candidateUse=false;
      assert.deepEqual(await candidate.enroll(native,candidateProof),proposed);
    const retainedSetup=store.get(setupKey);
      store.put(setupKey,{...retainedSetup,signed:{...baselineSigned,policy:JSON.stringify({
            ...JSON.parse(baselineSigned.policy),signature:trustSig})}});
    assert.equal(await candidate.current(workspace,node,graph),null);
      store.put(setupKey,retainedSetup);
    const retainedPhysical=store.get(physicalKey);
      store.put(physicalKey,{...retainedPhysical,installed:false});
      assert.equal(await candidate.current(workspace,node,graph),null);
      store.put(physicalKey,retainedPhysical);
    workspaceMirrored=false;
      assert.equal(await candidate.current(workspace,node,graph),null);
      workspaceMirrored=true;
    mirrored=false;
      assert.equal(await candidate.current(workspace,node,graph),null);
      mirrored=true;
    active=false;
      assert.equal(await candidate.current(workspace,node,graph),null);
      active=true;
    validatorLive=false;
      assert.equal(await candidate.current(workspace,node,graph),null);
      validatorLive=true;
    assert.equal(await candidate.review(workspace,node,graph)?.then(r=>r?.operationId),operationId);
    // The distinct owner signer uses the real independently recomputed
    // candidate.current, not a caller-provided prior/active boolean. The
    // existing passkey fixture separately covers the consumed witness.
    const accessKey=generateKeyPairSync('rsa',{modulusLength:2048}),origin='https://gate.example.test',team=
      'https://team.cloudflareaccess.com',actor='owner-fixture',email='owner@example.test';
    const tokenHeader=Buffer.from(JSON.stringify({alg:'RS256',kid:'fixture'})).toString('base64url'),tokenClaims=
      Buffer.from(JSON.stringify({iss:team,sub:actor,email,type:'app',aud:['fixture'],iat:sec,exp:
        sec+900})).toString('base64url'),tokenBody=tokenHeader+'.'+tokenClaims;
    const ownerProof={origin,jwt:tokenBody+'.'+nodeSign('RSA-SHA256',Buffer.from(tokenBody),accessKey.privateKey).toString('base64url')};
    const ownerJWK=await crypto.subtle.exportKey('jwk',owner.privateKey),ownerPrivate=JSON.stringify({kty:
        ownerJWK.kty,crv:ownerJWK.crv,x:ownerJWK.x,y:ownerJWK.y,d:ownerJWK.d});
    const signerEnv={WORKSPACE_ID:workspace,REBASELINE_OWNER_APPROVAL_ENABLED:'true',OWNER_POLICY_STEPUP_ENABLED:
        'true',OWNER_POLICY_PASSKEY_MODE:'legacy-gate',SYNC_AUTHORITY_STATUS_MODE:'production',SYNC_AUTHORITY_GRAPH_ID:
        graph,BASELINE_POLICY_SIGNER_ENABLED:'true',BASELINE_POLICY_SIGNING_PRIVATE_JWK:ownerPrivate,
        BASELINE_POLICY_DEVICE_PIN:JSON.stringify(sourcePin),
        REBASELINE_TARGET_SCHEMA_SHA256:approvedTarget,BASELINE_POLICY_OWNER_FINGERPRINT:ownerFP,
        BASELINE_POLICY_COMMAND_SIGNER_FINGERPRINT:receiptFP,DASHBOARD_ORIGIN:origin,ACCESS_TEAM_URL:team,ACCESS_AUDIENCE:
        'fixture',ACCESS_OWNER_SUB:actor,LEGACY_GATE_OWNER_EMAIL:email};
    const nonce=Buffer.alloc(32,6).toString('base64url'),witness={proposalSHA256:proposed.proposalSHA256,
        intentDigest:await authDigest(JSON.stringify(['wick:rebaseline-passkey:v1',workspace,actor,email,origin,
        reviewed])),challengeDigest:'8'.repeat(64),nonceDigest:await sha(nonce)};
    let consumed=false;
      const consume=async(op:string,n:string,w:unknown,jd:string)=>{if(consumed||op!==operationId||n!==nonce||
        JSON.stringify(w)!==JSON.stringify(witness)||jd!==await sha(ownerProof.jwt))return false;
        consumed=true;
        return true;
        };
    const signerOptions={fetchKeys:async()=>[{...accessKey.publicKey.export({format:'jwk'}),kid:'fixture'}]};
    const signedApproval=await signRebaselineApproval(reviewed,ownerProof,nonce,witness,signerEnv,
      candidate.current,consume,signerOptions);
      assert.ok(signedApproval);
      const reorderedApproval={...reordered(signedApproval),proposal:{...reordered(signedApproval.proposal),
        prior:{...reordered(signedApproval.proposal.prior),
          physicalChain:reordered(signedApproval.proposal.prior.physicalChain)},
        target:reordered(signedApproval.proposal.target),validator:reordered(signedApproval.proposal.validator)},
        witness:reordered(signedApproval.witness)};
      await assert.rejects(verifyRebaselineApproval(reorderedApproval,workspace,owner.publicKey,Math.floor(Date.now()/1000)));
      assert.deepEqual(await verifyRebaselineApproval(orderedRebaselineRPCApproval(reorderedApproval),workspace,
        owner.publicKey,Math.floor(Date.now()/1000)),signedApproval);
      assert.throws(()=>orderedRebaselineRPCApproval({...reorderedApproval,extra:true}));
      assert.throws(()=>orderedRebaselineRPCProposal({...reorderedApproval.proposal,target:{
        ...reorderedApproval.proposal.target,extra:true}}));
      assert.ok(consumed);
    assert.deepEqual(await verifyRebaselineApproval(signedApproval,workspace,owner.publicKey,Math.floor(Date.now()/1000)),signedApproval);
    assert.equal(await signRebaselineApproval(reviewed,ownerProof,nonce,witness,signerEnv,candidate.current,consume,signerOptions),null);
    // Existing recipient approved for the exact *legacy* baseline can
    // still read during staging and after private staged receipt commit.
    const recipientNode='old-recipient',recipientEnvelope='9'.repeat(64),ticketHash='T'.repeat(43),recipientRecovery='f'.repeat(64);
    const joinIntent:JoinRestoreIntent={kind:'r2-existing-baseline',workspace,graphId:graph,ticketHash,sourceNode:
        node,recipientNode,sourceRecoveryFingerprint:recovery,recipientFingerprint:Buffer.alloc(32,
        9).toString("base64url"),recipientRecoveryFingerprint:recipientRecovery,dataset:'all',manifestDigest:
        baselineDigest,receiptDigest:current.baselineCurrentReceiptSHA256,generation:1,keyEpoch:1,policyEpoch:1,expiresAt:now+300_000};
    let joinedEnvelope=false,joinSeq=0;
      const joinSeen=new Set<string>();
    joinPolicy=createJoinR2RestorePolicy({store,workspace,graphId:graph,now:()=>now,live:async(w,n)=>active&&
        w===workspace&&(n===node||n===recipientNode),sourceEvidence:(w,n,d,g)=>baseline.joinSourceEvidence(w,n,d,g),
        historicalSourceEvidence:(i,sig)=>baseline.historicalSourceEvidence(i,sig),verifiedPossession:async()=>true,
        verifyOwner:async(_,v)=>v==='reviewed',signPermit:async body=>
        physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},joinKey.privateKey,
        enc.encode(body)))),authenticatePoll:async()=>true,authenticate:async(q,cred)=>{if(typeof cred!=='string'||
          !cred.startsWith(JSON.stringify(q)+':')||joinSeen.has(cred))return false;
          joinSeen.add(cred);
          return true;
          },committedEnvelope:async(_,d)=>joinedEnvelope&&d===recipientEnvelope,committedChunk:async(i,index,d)=>
        baseline.joinCommittedChunk(i,index,d)});
    await joinPolicy.approve(joinIntent,{workspace,sourceNode:node,dataset:'all',strategy:'logical-merge',graphId:
        graph,ticketHash,expiresAt:now-1,manifestDigest:baselineDigest,receiptDigest:joinIntent.receiptDigest,generation:1,
        keyEpoch:1,signature:'fixture'},{nodeId:recipientNode,fingerprint:joinIntent.recipientFingerprint,
        recoveryFingerprint:recipientRecovery,recoveryPublic:'fixture'},'reviewed');
    const joinBase={ticketHash,manifestDigest:baselineDigest,recipientNode},joinCred=(q:JoinRestoreProof)=>
      JSON.stringify(q)+':'+(++joinSeq);
    const publishJoin:JoinRestoreProof={...joinBase,actor:node,action:'publish-envelope',schemaDigest:
        'b'.repeat(64),envelopeDigest:recipientEnvelope};
    await joinPolicy.authorize(publishJoin,joinCred(publishJoin));
      joinedEnvelope=true;
    const priorJoin=async()=>{const get:JoinRestoreProof={...joinBase,actor:recipientNode,action:'read-manifest'};
        const original=await baseline.readJoinManifest(get,joinCred(get));
        assert.equal(await sha(JSON.stringify(original.receipt)),joinIntent.receiptDigest);
        assert.deepEqual(original.manifest,manifest);
        const getChunk:JoinRestoreProof={...joinBase,actor:recipientNode,action:'read-chunk',index:0,chunkDigest:
          manifest.chunkSHA256s[0]};
        assert.deepEqual(await baseline.readJoinChunk(getChunk,joinCred(getChunk)),b);
        };
    await priorJoin();
    const target=reviewed.target,newBody=new Uint8Array(CHUNK_BYTES).fill(7),chunkCount=154,aggregate=createHash('sha256');
    for(let i=0;
      i<chunkCount;
      i++)aggregate.update(newBody);
    const stagedManifest={...manifest,snapshotId:target.snapshotId,keyId:target.keyId,keyEpoch:target.keyEpoch,
        policyEpoch:target.policyEpoch,plainBytes:CHUNK_BYTES*chunkCount-1,cipherBytes:CHUNK_BYTES*chunkCount,cipherSHA256:
        aggregate.digest('hex'),chunkSHA256s:Array(chunkCount).fill(await sha(newBody))};
    const stagedRaw=JSON.stringify(stagedManifest),stagedDigest=await sha(stagedRaw);
    const stagedProof=(action:string,index?:number)=>JSON.stringify({action,workspace,actor_node:node,
        manifestSHA256:stagedDigest,...(index===undefined?{}:{index,chunkSHA256:stagedManifest.chunkSHA256s[index]})});
    const originalHeadKey='chunk:verified-head:'+JSON.stringify([workspace,'all',node,node]),originalHead=
      store.get(originalHeadKey),legacyRuleKey='chunk:rule:'+JSON.stringify([workspace,'all',node,node]),originalRule=store.get(legacyRuleKey);
    const originalBaseline=store.get('chunk:manifest:'+baselineDigest),initialWrites=chunkWrites;
    await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
      assert.equal(chunkWrites,initialWrites);
    await assert.rejects(baseline.stageRebaseline({...signedApproval,signature:'A'.repeat(86)}));
    // Cheap readbacks report nothing before the full staging authorities ran.
    assert.equal(await envelopeRegistry.rebaselineStaged(signedApproval),false);
      assert.equal(baseline.rebaselineStaged(signedApproval),false);
    const stagedEnvelopeStatus=await envelopeRegistry.stageRebaseline(signedApproval);
      assert.equal(stagedEnvelopeStatus.created,true);
    assert.equal(await envelopeRegistry.rebaselineStaged(signedApproval),true);
      assert.equal(baseline.rebaselineStaged(signedApproval),false);
    // Linked retry after a signed release: the expired earlier attempt still
    // holds the per-target stage slot (the slot key has no key id). With an
    // activation decision row it stays held (named refusal); released and
    // never decided, the slot is reclaimed for this exact new approval.
    const slotKey='chunk:rebaseline:slot:'+JSON.stringify([workspace,'all',node,node]),heldId='0'.repeat(64);
    store.put('chunk:rebaseline:stage:'+heldId,{approval:{...signedApproval,proposal:{...signedApproval.proposal,
        operationId:'1'.repeat(64),expiresAt:1},witness:{...signedApproval.witness,proposalSHA256:heldId}},fence:{}});
    store.put(slotKey,heldId);
    store.put('chunk:rebaseline:decision:'+heldId,{phase:'prepared'});
    await assert.rejects(baseline.stageRebaseline(signedApproval),{message:'chunk_denied:stage_slot_held'});
    assert.equal(store.get(slotKey),heldId);
    store.remove('chunk:rebaseline:decision:'+heldId);
    const stagedStatus=await baseline.stageRebaseline(signedApproval);
      assert.equal(stagedStatus.status,'staged');
    assert.equal(store.get(slotKey),signedApproval.witness.proposalSHA256);
    assert.deepEqual((store.get('chunk:rebaseline:slot-released:'+heldId) as {releasedFor:string}).releasedFor,
      signedApproval.witness.proposalSHA256);
    assert.equal(baseline.rebaselineStaged(signedApproval),true);
    // Exact match only: another signature or operation is never "staged".
    for(const other of [{...signedApproval,signature:'A'.repeat(86)},{...signedApproval,proposal:{...signedApproval.proposal,
        expiresAt:signedApproval.proposal.expiresAt-1}}]){
      assert.equal(await envelopeRegistry.rebaselineStaged(other),false);
        assert.equal(baseline.rebaselineStaged(other),false);}
      assert.deepEqual(await baseline.stageRebaseline(signedApproval),stagedStatus);
    assert.deepEqual(store.get(originalHeadKey),originalHead);
      assert.deepEqual(store.get(legacyRuleKey),originalRule);
    await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
      assert.equal(chunkWrites,initialWrites);
    const newLocal:EnvelopeScope={purpose:'snapshot',workspace,dataset:'all',sender:node,receiver:node,keyId:
        target.keyId,keyEpoch:target.keyEpoch,recoveryFingerprint:target.sourceRecoveryFingerprint,envelopeSHA256:target.envelopeSHA256};
    const newWorkspace:EnvelopeScope={...newLocal,purpose:'workspace-recovery',receiver:'workspace-recovery',
        recoveryFingerprint:reviewed.workspaceRecoveryFingerprint,envelopeSHA256:target.workspaceEnvelopeSHA256};
    const newDelta:EnvelopeScope={...newLocal,purpose:'delta',dataset:'sqlite-db',keyId:target.deltaKeyId,keyEpoch:
        target.deltaKeyEpoch,envelopeSHA256:target.deltaEnvelopeSHA256};
    const stageEnvelopeProof=(scope:EnvelopeScope)=>JSON.stringify({action:'store_rebaseline_key_envelope',
        workspace,actor_node:node,operationId:reviewed.operationId,proposalSHA256:proposed.proposalSHA256,purpose:
        scope.purpose,dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:
        scope.keyEpoch,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
    const mirrorStage=async(scope:EnvelopeScope,bytes:Uint8Array)=>{
        assert.deepEqual(await stagedReplica.mirror(signedApproval,scope,bytes),{verified:true});
        assert.equal(await stagedReplica.verify(signedApproval,scope),true);
        };
    await envelopeRegistry.publishRebaseline(signedApproval,newLocal,newLocalBody,stageEnvelopeProof(newLocal));
      await mirrorStage(newLocal,newLocalBody);
    await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
    await envelopeRegistry.publishRebaseline(signedApproval,newWorkspace,newWorkspaceBody,
      stageEnvelopeProof(newWorkspace));
      await mirrorStage(newWorkspace,newWorkspaceBody);
    await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
    await envelopeRegistry.publishRebaseline(signedApproval,newDelta,newDeltaBody,stageEnvelopeProof(newDelta));
      await mirrorStage(newDelta,newDeltaBody);
    assert.equal(await envelopeRegistry.committed(oldLocal),true);
      assert.equal(await envelopeRegistry.committed(oldWorkspace),true);
      assert.equal(await envelopeRegistry.committed(oldDelta),true);
    await assert.rejects(envelopeRegistry.resolveCommitted({purpose:newLocal.purpose,workspace,dataset:
        newLocal.dataset,sender:node,receiver:node,keyId:newLocal.keyId,keyEpoch:newLocal.keyEpoch}));
    stagedMirror=false;
      await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
      stagedMirror=true;
    const wrongStage={...stagedManifest,snapshotId:'wrong'},wrongRaw=JSON.stringify(wrongStage),wrongDigest=
      await sha(wrongRaw);
      await assert.rejects(baseline.begin(wrongRaw,wrongDigest,JSON.stringify({action:'begin',workspace,actor_node:node,
        manifestSHA256:wrongDigest})));
    assert.throws(()=>baseline.setRule({...policyBase,keyId:target.keyId,keyEpoch:target.keyEpoch},true,1));
    // The source cannot reserve a staged manifest until the independently
    // anchored custody proof is signed and verified against the exact package.
    await assert.rejects(baseline.begin(stagedRaw,stagedDigest,stagedProof('begin')));
    const custodyKey=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
    const cj=await crypto.subtle.exportKey('jwk',custodyKey.publicKey),custodyPublic=JSON.stringify({crv:cj.crv,kty:cj.kty,x:cj.x,y:cj.y});
    const custodyPin={publicJWK:custodyPublic,custodySignerFingerprint:await authDigest(custodyPublic),
        localCustodyRef:"a".repeat(64),corePQPublicFingerprint:"b".repeat(64),corePQBundleSHA256:"c".repeat(64)};
    let custodyRecord:string|null=null;
    const sourceSigner=createRebaselineSourceProvisioning({store,workspace,graphId:graph,ownerPublicJWK:ownerPin,
        ownerFingerprint:ownerFP,sourcePin:JSON.stringify(sourcePin),ownerPin:owner.publicKey,receiptPin:signing.publicKey,
        current:candidate.current,ownerPackages:async(w,n)=>ownerState.readRebaselineOwnerPackages(w,n),staged:async a=>
        envelopeRegistry.rebaselineStageFence(a)&&await stagedReplica.verify(a,newLocal)&&await stagedReplica.verify(a,
        newWorkspace)&&await stagedReplica.verify(a,newDelta),detached:async(a,m,r)=>detachedCheck(a,m,r),custody:async(_a,
        pkg)=>verifyRebaselineSourceCustody(custodyRecord,pkg,custodyPin,Math.floor(now/1000)),now:()=>now});
    const sourcePackage=await sourceSigner.signSource(signedApproval,owner.privateKey);
      assert.deepEqual(await sourceSigner.signSource(signedApproval,owner.privateKey),sourcePackage);
    const t=JSON.parse(sourcePackage.trust),sp=JSON.parse(sourcePackage.policy),c=sp.policy;
    const custodyBody={format:"wick-control-plane-baseline-recovery-custody-v1",workspace:c.workspace,node_id:
        c.node_id,graph_id:c.graph_id,recovery_fingerprint:c.recovery_fingerprint,recovery_private_path:
        t.trust.recovery_private_path,mode:"same-node-local",offline_custody_ref:"",synthetic_recovery_proof_sha256:
        "1".repeat(64),core_custody_ref:"same-node-local-core",core_recovery_proof_sha256:"2".repeat(64),trust_sha256:
        await sha(JSON.stringify(t.trust)),policy_sha256:await sha(JSON.stringify(c)),issued_at:Math.floor(now/1000),
        expires_at:c.expires_at,local_loss_accepted:true,local_custody_ref:custodyPin.localCustodyRef,
        core_pq_public_fingerprint:custodyPin.corePQPublicFingerprint,core_pq_bundle_sha256:custodyPin.corePQBundleSHA256};
    custodyRecord=JSON.stringify({format:"wick-control-plane-baseline-provisioning-v1",owner_public_der:
        sourcePackage.owner_public_der,custody_public_der:Buffer.from(await crypto.subtle.exportKey("spki",
        custodyKey.publicKey) as ArrayBuffer).toString("base64"),trust:t,policy:sp,custody:{custody:custodyBody,signature:
          nodeSign("sha256",Buffer.from("wick/control-plane/baseline-recovery-custody/v1\0"+JSON.stringify(custodyBody)),
          KeyObject.from(custodyKey.privateKey)).toString("base64")}});
    assert.equal(await verifyRebaselineSourceCustody(custodyRecord,sourcePackage,custodyPin,Math.floor(now/1000)),true);
    custodyCheck=a=>JSON.stringify(a)===JSON.stringify(signedApproval)?verifyRebaselineSourceCustody(custodyRecord,
      sourcePackage,custodyPin,Math.floor(now/1000)):Promise.resolve(false);
    await baseline.begin(stagedRaw,stagedDigest,stagedProof('begin'));
    await priorJoin();
      const readsAfterBegin=fullReads,fencesAfterBegin=fenceReads;
    active=false;
      await assert.rejects(baseline.ensure(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('ensure',0),newBody));
      active=true;
    const stageClock=now;
      now=reviewed.expiresAt*1000;
      await assert.rejects(baseline.ensure(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('ensure',0),newBody));
      now=stageClock;
    assert.equal(chunkWrites,initialWrites);
    loseChunk=true;
      await assert.rejects(baseline.ensure(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('ensure',0),
      newBody));
      assert.equal(chunkWrites,initialWrites+1);
    const originalDeltaPolicy=envelopeStore.store.get(oldDeltaPolicyKey);
    revokeEnvelopeDuringPhase=true;
      await assert.rejects(baseline.ensure(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('ensure',0),newBody));
    assert.equal(envelopeRegistry.rebaselineStageFence(signedApproval),false);
      assert.equal(chunkWrites,initialWrites+1);
    await assert.rejects(baseline.status(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('status',0)));
    await priorJoin();
    // Restore only the synthetic registry fixture to test authorized retry.
    envelopeStore.store.put(oldDeltaPolicyKey,originalDeltaPolicy);
      assert.equal(envelopeRegistry.rebaselineStageFence(signedApproval),true);
    await priorJoin();
    for(let i=0;
      i<chunkCount;
      i++){
      await baseline.ensure(stagedDigest,i,stagedManifest.chunkSHA256s[i],stagedProof('ensure',i),newBody);
      if(i===70)await priorJoin();
    }
    assert.equal(fullReads,readsAfterBegin,'154 chunk phases must not repeat expensive owner evidence');
    const phaseFenceReads=fenceReads-fencesAfterBegin;
      assert.ok(phaseFenceReads>=154*9&&phaseFenceReads<=154*9+10,`bounded lightweight fence count ${phaseFenceReads}`);
    console.log('154-chunk fixture full owner reads during phases: 0, lightweight envelope checks:',phaseFenceReads);
    await priorJoin();
    stagedMirror=false;
      await assert.rejects(baseline.commit(stagedDigest,stagedProof('commit')));
      stagedMirror=true;
    const custodySaved=custodyRecord;
      custodyRecord=null;
      await assert.rejects(baseline.commit(stagedDigest,stagedProof('commit')));
      custodyRecord=custodySaved;
    const stagedReceipt=await baseline.commit(stagedDigest,stagedProof('commit'));
      assert.equal(stagedReceipt.claims[1],stagedDigest);
      assert.deepEqual(await baseline.commit(stagedDigest,stagedProof('commit')),stagedReceipt);
    assert.deepEqual(await baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],
      stagedProof('read_chunk',0)),newBody);
      assert.deepEqual(await baseline.readChunk(stagedDigest,153,stagedManifest.chunkSHA256s[153],stagedProof('read_chunk',153)),newBody);
    revokeEnvelopeDuringRead=true;
      await assert.rejects(baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',
      0)));
      await assert.rejects(baseline.commit(stagedDigest,stagedProof('commit')));
      await priorJoin();
      envelopeStore.store.put(oldDeltaPolicyKey,originalDeltaPolicy);
    await priorJoin();
      assert.equal(chunkWrites,initialWrites+chunkCount);
      assert.deepEqual(store.get(originalHeadKey),originalHead);
      assert.deepEqual(store.get(legacyRuleKey),originalRule);
      assert.deepEqual(store.get('chunk:manifest:'+baselineDigest),originalBaseline);
    assert.equal((await baseline.joinSourceEvidence(workspace,node,'all',graph)).manifestDigest,baselineDigest);
    assert.equal(await baseline.joinCommittedChunk({...joinIntent,manifestDigest:stagedDigest,receiptDigest:
        await sha(JSON.stringify(stagedReceipt))},0,stagedManifest.chunkSHA256s[0]),false);
    assert.deepEqual(await baseline.joinSourceEvidence(workspace,node,'all',graph),{workspace,sourceNode:node,
        dataset:'all',graphId:graph,manifestDigest:baselineDigest,receiptDigest:current.baselineCurrentReceiptSHA256,
        generation:1,keyEpoch:1,recoveryFingerprint:recovery,policyEpoch:1,workspaceRecoveryFingerprint:wsRecovery,
        workspaceRecoveryEnvelopeSHA256:wsEnvelope,workspaceRecoveryKeyId:'snapshot'});
    // Actual independently signed staged-only permit and detached validator
    // report. The fixture's separate validator proof-v1 key is the one pinned
    // by the single owner approval (not the source or owner signer key).
    const stagedReceiptDigest=await sha(JSON.stringify(stagedReceipt)),expectedValidation={manifestSHA256:
        stagedDigest,receiptSHA256:stagedReceiptDigest};
    const permitBody={version:1,audience:rebaselineValidationAudience,operationId:reviewed.operationId,
        proposalSHA256:proposed.proposalSHA256,workspace,sourceNode:node,validator,graphId:graph,manifestSHA256:
        stagedDigest,receiptSHA256:stagedReceiptDigest,snapshotId:target.snapshotId,keyId:target.keyId,keyEpoch:
        target.keyEpoch,policyEpoch:target.policyEpoch,generation:1,schemaSHA256:reviewed.schemaSHA256,
        recipientEnvelopeSHA256:'c'.repeat(64),expiresAt:reviewed.expiresAt} as const;
    const validationPermit=await signRebaselineValidationPermit(permitBody,signedApproval,expectedValidation,
      joinKey.privateKey,Math.floor(now/1000),async body=>JSON.stringify(body)===JSON.stringify(permitBody));
    const validatorIdentity=async(w:string,n:string)=>w===workspace&&n===validator.nodeId&&validatorLive?{nodeId:n,
        recoveryFingerprint:validator.recoveryFingerprint,proofPublicJWK:validatorJWK,live:true as const}:null;
    const permitKey='fixture-validation-permit:'+reviewed.operationId,resultKey='fixture-validation-result:'+reviewed.operationId;
    store.put(permitKey,validationPermit);
    const durablePermit=async p=>JSON.stringify(store.get(permitKey))===JSON.stringify(p),durableResult=async(p,
      r)=>await durablePermit(p)&&JSON.stringify(store.get(resultKey))===JSON.stringify(r);
    const reorderedAccess={permit:{...reordered(validationPermit),body:{...reordered(validationPermit.body),
      validator:reordered(validationPermit.body.validator)}},approval:reorderedApproval};
    assert.deepEqual(orderedRebaselineRPCValidationAccess(reorderedAccess),{approval:signedApproval,permit:validationPermit});
    assert.throws(()=>orderedRebaselineRPCValidationAccess({...reorderedAccess,extra:true}));
    grantCheck=async a=>validatorLive&&JSON.stringify(a.approval)===JSON.stringify(signedApproval)&&await durablePermit(a.permit);
    assert.deepEqual(await baseline.readStagedRebaselineEvidence(signedApproval),{manifest:stagedManifest,receipt:
        stagedReceipt,manifestSHA256:stagedDigest,receiptSHA256:stagedReceiptDigest,workspaceScope:newWorkspace});
    assert.equal(await baseline.stagedValidationFence(signedApproval,stagedDigest,stagedReceiptDigest),true);
    const access={approval:signedApproval,permit:validationPermit};
    assert.deepEqual(await baseline.readStagedRebaselineChunk(access,0,stagedManifest.chunkSHA256s[0]),newBody);
    await assert.rejects(baseline.readStagedRebaselineChunk(access,0,"f".repeat(64)));
    validatorLive=false;
      await assert.rejects(baseline.readStagedRebaselineChunk(access,0,stagedManifest.chunkSHA256s[0]));
      validatorLive=true;
    revokeEnvelopeDuringRead=true;
      await assert.rejects(baseline.readStagedRebaselineChunk(access,0,stagedManifest.chunkSHA256s[0]));
      await priorJoin();
      envelopeStore.store.put(oldDeltaPolicyKey,originalDeltaPolicy);

    const detachedBody={version:1,audience:rebaselineDetachedAudience,operationId:reviewed.operationId,
        proposalSHA256:proposed.proposalSHA256,permitSHA256:await rebaselineValidationPermitSHA256(validationPermit),
        workspace,sourceNode:node,validatorNode:validator.nodeId,validatorProofFingerprint:validator.proofFingerprint,
        graphId:graph,manifestSHA256:stagedDigest,receiptSHA256:stagedReceiptDigest,schemaSHA256:reviewed.schemaSHA256,
        integrity:'ok',foreignKeys:'ok',scratchCleaned:true,liveInstall:false,verifiedAt:Math.floor(now/1000)} as const;
    const detachedReport={body:detachedBody,signature:
        physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},
        validatorKey.privateKey,enc.encode(rebaselineDetachedDomain+JSON.stringify(detachedBody)))))};
    const reportSHA=await rebaselineDetachedValidationSHA256(detachedReport),reportIntent=
      enc.encode(JSON.stringify({action:'rebaseline_validation_report',workspace,actor_node:validator.nodeId,operationId:
        reviewed.operationId,permitSHA256:detachedBody.permitSHA256,manifestSHA256:stagedDigest,receiptSHA256:
        stagedReceiptDigest,validatorNode:validator.nodeId,reportSHA256:reportSHA})),tokenHash=Buffer.alloc(32,5).toString('base64url');
    const machineInput=await deviceProofInput(workspace,validator.nodeId,'POST',SYNC_PROOF_PATH,'1',tokenHash,
      reportIntent),reportCredential=physicalSignatureText(new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:
        'SHA-256'},validatorKey.privateKey,machineInput)));
    const proofRequest=new Request('https://internal.invalid'+SYNC_PROOF_PATH,{method:'POST',headers:{
          'x-wick-device-proof':reportCredential,'x-wick-sequence':'1'},body:reportIntent});
    assert.equal(await verifyDeviceProof({id:validator.nodeId,deviceKey:validatorJWK as any},workspace,
      proofRequest,tokenHash,reportIntent),true);
    assert.equal(await verifyDeviceProof({id:node,deviceKey:{kty,crv,x,y}},workspace,proofRequest,tokenHash,reportIntent),false);
    assert.deepEqual(await verifyRebaselineDetachedReport(detachedReport,validationPermit,signedApproval,
      expectedValidation,joinKey.publicKey,Math.floor(now/1000),validatorIdentity,durablePermit),detachedReport);
    store.put(resultKey,detachedReport);
    detachedCheck=async(a,m,r)=>{try{const proof=await verifyDetachedValidation(store.get(resultKey),
          store.get(permitKey),a,{manifestSHA256:m,receiptSHA256:r},joinKey.publicKey,Math.floor(now/1000),validatorIdentity,
          durablePermit,durableResult);
          return {proofSHA256:await rebaselineDetachedValidationSHA256(proof),manifestSHA256:m,receiptSHA256:r,validatorNode:
            proof.body.validatorNode,validatorProofFingerprint:proof.body.validatorProofFingerprint,
            validatorRecoveryFingerprint:validationPermit.body.validator.recoveryFingerprint};
          }catch{return null;
          }};
    const detached=await detachedCheck(signedApproval,stagedDigest,stagedReceiptDigest);
      assert.ok(detached);
    const newProvision=await sourceSigner.signProvision(signedApproval,sourcePackage,stagedManifest,stagedReceipt,
      detached,owner.privateKey);
      assert.equal(await sourceSigner.signProvision(signedApproval,sourcePackage,stagedManifest,stagedReceipt,detached,
      owner.privateKey),newProvision);
    const verifiedProvision=await sourceSigner.verifyProvision(signedApproval,sourcePackage,stagedManifest,
      stagedReceipt,detached,newProvision),newChain=verifiedProvision.policy.chain;
    provisionCheck=async(a,m,r,d,raw)=>{try{return typeof raw==='string'?await sourceSigner.verifyProvision(a,
          sourcePackage,m,r,d,raw):null;
          }catch{return null;
          }};
    // Synthetic snapshot/restore of only the in-memory SQLite fixtures lets
    // us test independent abort and commit crash branches from same proof.
    const take=(database:DatabaseSync)=>database.prepare('SELECT k,v FROM state ORDER BY k').all() as {k:string,v:string}[];
    const restore=(database:DatabaseSync,rows:{k:string,v:string}[])=>{
        database.exec('BEGIN IMMEDIATE;DELETE FROM state');
        const insert=database.prepare('INSERT INTO state(k,v) VALUES(?,?)');
        for(const r of rows)insert.run(r.k,r.v);
        database.exec('COMMIT');
        };
    const beforeCAS=take(db),beforeEnvelopeCAS=take(envelopeStore.db);
    // Separate synthetic clock branch: ordinary receipt expires after 900s,
    // but exact historical staged receipt remains usable under the original
    // still-live owner/validator permit. No renewal or new digest allowed.
    const beforeExpiryClock=now;
      now=Number(stagedReceipt.claims[15])*1000+1000;
    assert.ok(now>beforeExpiryClock&&now<reviewed.expiresAt*1000);
    assert.deepEqual((await baseline.readStagedRebaselineEvidence(signedApproval)).receipt,stagedReceipt);
    assert.deepEqual(await baseline.receipt(stagedRaw,stagedDigest,stagedProof("receipt")),stagedReceipt);
    assert.deepEqual(await baseline.commit(stagedDigest,stagedProof("commit")),stagedReceipt);
    assert.equal(await baseline.stagedValidationFence(signedApproval,stagedDigest,stagedReceiptDigest),true);
    assert.equal(await baseline.stagedValidationFence(signedApproval,stagedDigest,"f".repeat(64)),false);
    assert.deepEqual(await baseline.readStagedRebaselineChunk(access,0,stagedManifest.chunkSHA256s[0]),newBody);
    await assert.rejects(baseline.renewReceipt(stagedRaw,stagedDigest,stagedProof('renew_receipt')));
    validatorLive=false;
      await assert.rejects(baseline.readStagedRebaselineChunk(access,0,stagedManifest.chunkSHA256s[0]));
      validatorLive=true;
    const clockedDetached=await detachedCheck(signedApproval,stagedDigest,stagedReceiptDigest);
      assert.ok(clockedDetached);
    assert.equal(await sourceSigner.signProvision(signedApproval,sourcePackage,stagedManifest,stagedReceipt,
      clockedDetached,owner.privateKey),newProvision);
    const historicalFreeze=await envelopeRegistry.freezeRebaseline(signedApproval),historicalActivation=
      await baseline.activateRebaseline(signedApproval,historicalFreeze.freezeSHA256,newProvision);
    const reorderedActivation={...reordered(historicalActivation),body:{...reordered(historicalActivation.body),
      prior:{...reordered(historicalActivation.body.prior),physicalChain:reordered(historicalActivation.body.prior.physicalChain)},
      target:historicalActivation.body.target?{...reordered(historicalActivation.body.target),
        physicalChain:reordered(historicalActivation.body.target.physicalChain)}:null}};
    assert.deepEqual(orderedRebaselineRPCActivation(reorderedActivation),historicalActivation);
    assert.throws(()=>orderedRebaselineRPCActivation({...reorderedActivation,extra:true}));
    assert.equal(historicalActivation.body.target?.baselineReceiptSHA256,stagedReceiptDigest);
    await envelopeRegistry.settleRebaseline(signedApproval,historicalActivation);
      await baseline.finalizeRebaseline(signedApproval);
    assert.equal((await baseline.finalizedSourceActivation(signedApproval)).activation.body.target?.baselineReceiptSHA256,
      stagedReceiptDigest);
    // Reset only isolated synthetic SQLite/clock state to exercise the
    // independent old-Join-valid crash branches below, not production data.
    restore(db,beforeCAS);
      restore(envelopeStore.db,beforeEnvelopeCAS);
      now=beforeExpiryClock;
    activationSignCount=0;
      activationRecoverCount=0;
      signedDecisions.clear();

    const oldDeltaBody=new Uint8Array([1,2]),oldDeltaRaw=JSON.stringify({...chain,generation:2,
        previousReceiptSHA256:chain.rootReceiptSHA256,cipherBytes:oldDeltaBody.length,cipherSHA256:await sha(oldDeltaBody)});
    const freezeAbort=await envelopeRegistry.freezeRebaseline(signedApproval);
      signFailure='before';
    await assert.rejects(baseline.activateRebaseline(signedApproval,freezeAbort.freezeSHA256,newProvision));
    assert.equal((await call('publish',oldDeltaRaw,oldDeltaBody)).status,403);
      await priorJoin();
    await assert.rejects(baseline.activateRebaseline(signedApproval,freezeAbort.freezeSHA256,newProvision));
      assert.equal(activationSignCount,1);
    const abort=await baseline.abortRebaseline(signedApproval,freezeAbort.freezeSHA256);
      assert.equal(abort.body.decision,'abort');
      assert.equal(baseline.durableActivation(abort),true);
    assert.deepEqual(await envelopeRegistry.settleRebaseline(signedApproval,abort),{decision:'abort',created:true});
      await priorJoin();
    await assert.rejects(baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',0)));
    assert.equal((await call('status',rawChain)).status,200);
      assert.equal((await baseline.joinSourceEvidence(workspace,node,'all',graph)).manifestDigest,baselineDigest);
    restore(db,beforeCAS);
      restore(envelopeStore.db,beforeEnvelopeCAS);
      signedDecisions.clear();
      activationSignCount=0;
      activationRecoverCount=0;
    const freezeCommit=await envelopeRegistry.freezeRebaseline(signedApproval);
      signFailure='after';
    await assert.rejects(baseline.activateRebaseline(signedApproval,freezeCommit.freezeSHA256,newProvision));
      assert.equal(activationSignCount,1);
    const orphan=[...signedDecisions.values()][0];
      assert.ok(orphan);
      assert.equal(baseline.durableActivation(orphan),false);
      await assert.rejects(envelopeRegistry.settleRebaseline(signedApproval,orphan));
    await priorJoin();
      assert.equal((await call('publish',oldDeltaRaw,oldDeltaBody)).status,403);
    validatorLive=false;
      await assert.rejects(baseline.activateRebaseline(signedApproval,freezeCommit.freezeSHA256,newProvision));
      validatorLive=true;
    failAfterRecovery=true;
      await assert.rejects(baseline.activateRebaseline(signedApproval,freezeCommit.freezeSHA256,newProvision));
      assert.equal(activationRecoverCount,1);
      assert.equal(baseline.durableActivation(orphan),false);
    const committedActivation=await baseline.activateRebaseline(signedApproval,freezeCommit.freezeSHA256,
      newProvision);
      assert.deepEqual(committedActivation,orphan);
      assert.equal(activationSignCount,1);
      assert.equal(activationRecoverCount,1);
      assert.equal(baseline.durableActivation(committedActivation),true);
    assert.deepEqual(await baseline.retainedDecision(signedApproval),committedActivation);
      assert.deepEqual(await baseline.activateRebaseline(signedApproval,freezeCommit.freezeSHA256,newProvision),committedActivation);
    await assert.rejects(baseline.abortRebaseline(signedApproval,freezeCommit.freezeSHA256));
      await assert.rejects(baseline.finalizeRebaseline(signedApproval));
    await assert.rejects(baseline.joinSourceEvidence(workspace,node,'all',graph));
      await priorJoin();
    await assert.rejects(baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',
      0)));
      assert.equal((await call('status',JSON.stringify(newChain))).status,403);
    await assert.rejects(baseline.readChunk(baselineDigest,0,manifest.chunkSHA256s[0],oldProof('read_chunk',0)));
      assert.equal((await call('publish',oldDeltaRaw,oldDeltaBody)).status,403);
    assert.deepEqual(await envelopeRegistry.settleRebaseline(signedApproval,committedActivation),{decision:'commit',created:true});
    validatorLive=false;
      await assert.rejects(baseline.finalizeRebaseline(signedApproval));
      await priorJoin();
      validatorLive=true;
    assert.deepEqual(await baseline.finalizeRebaseline(signedApproval),committedActivation);
      assert.deepEqual(await baseline.finalizeRebaseline(signedApproval),committedActivation);
    await priorJoin();
      assert.equal((await baseline.joinSourceEvidence(workspace,node,'all',graph)).manifestDigest,stagedDigest);
    assert.equal(await baseline.hasVerifiedBaseline(workspace),true);
    assert.deepEqual(await baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',0)),newBody);
    assert.deepEqual(await (await call('status',JSON.stringify(newChain))).json(),{generation:1,receiptSHA256:stagedReceiptDigest});
    assert.equal((await call('status',rawChain)).status,403);
      assert.equal((await call('publish',oldDeltaRaw,oldDeltaBody)).status,403);
    const nextRootDelta=new Uint8Array([8,9]),newRootRaw=JSON.stringify({...newChain,generation:2,
        previousReceiptSHA256:stagedReceiptDigest,cipherBytes:nextRootDelta.length,cipherSHA256:await sha(nextRootDelta)});
    assert.equal((await call('publish',newRootRaw,nextRootDelta)).status,200);
    assert.equal(store.get('physical:generation:'+JSON.stringify([workspace,'sqlite-db',node,node,2])),undefined,
      'new root must not recreate legacy alias');
    await priorJoin();
    // New ordinary Join can target only the finalized active new lineage.
    // Original static source pin remains unchanged; verified signed new
    // package and exact durable activation select the new key.
    const currentNew=await baseline.joinSourceEvidence(workspace,node,"all",graph),newJoinTicket="V".repeat(43);
    const newJoinIntent={...joinIntent,ticketHash:newJoinTicket,manifestDigest:currentNew.manifestDigest,
        receiptDigest:currentNew.receiptDigest,generation:1,keyEpoch:target.keyEpoch,policyEpoch:target.policyEpoch,expiresAt:now+300000};
    const workspaceJoin={...newJoinIntent,workspaceRecoveryFingerprint:wsRecovery,workspaceRecoveryEnvelopeSHA256:
        target.workspaceEnvelopeSHA256,workspaceRecoveryKeyId:target.keyId};
    const activeJoin=await baseline.activeRebaselineJoinEvidence(signedApproval,workspaceJoin);
    assert.equal(activeJoin.evidence.workspaceRecoveryKeyId,target.keyId);
      assert.equal(activeJoin.activation.body.target?.baselineReceiptSHA256,stagedReceiptDigest);
    await assert.rejects(baseline.activeRebaselineJoinEvidence(signedApproval,{...workspaceJoin,manifestDigest:baselineDigest}));
    await assert.rejects(baseline.activeRebaselineJoinEvidence(signedApproval,{...workspaceJoin,receiptDigest:"f".repeat(64)}));
    const verifiedActive=await verifyFinalizedRebaselineSourcePackage(signedApproval,sourcePackage,
      ownerState.readRebaselineOwnerPackages(workspace,node)!,{workspace,graphId:graph,ownerPublicJWK:ownerPin,
        ownerFingerprint:ownerFP,sourcePin:JSON.stringify(sourcePin),ownerPin:owner.publicKey});
    assert.equal(verifiedActive.policy.capture.Scope.KeyID,target.keyId);
      assert.equal(verifiedActive.policy.capture.ExpectedSchema,reviewed.schemaSHA256);
      assert.equal(sourcePin.key_id,"snapshot");
    await assert.rejects(verifyFinalizedRebaselineSourcePackage(signedApproval,{...sourcePackage,owner_public_der:
        "bad"},ownerState.readRebaselineOwnerPackages(workspace,node)!,{workspace,graphId:graph,ownerPublicJWK:ownerPin,
        ownerFingerprint:ownerFP,sourcePin:JSON.stringify(sourcePin),ownerPin:owner.publicKey}));
    assert.deepEqual(await joinPolicy.approve(newJoinIntent,{workspace,sourceNode:node,dataset:"all",strategy:
        "logical-merge",graphId:graph,ticketHash:newJoinTicket,expiresAt:now-1,manifestDigest:newJoinIntent.manifestDigest,
        receiptDigest:newJoinIntent.receiptDigest,generation:1,keyEpoch:target.keyEpoch,signature:"fixture"},{nodeId:
        recipientNode,fingerprint:newJoinIntent.recipientFingerprint,recoveryFingerprint:recipientRecovery,recoveryPublic:
        "fixture"},"reviewed"),{status:"approved"});
    const newJoinBase={ticketHash:newJoinTicket,manifestDigest:stagedDigest,recipientNode},newPublish:
      JoinRestoreProof={...newJoinBase,actor:node,action:"publish-envelope",schemaDigest:reviewed.schemaSHA256,envelopeDigest:recipientEnvelope};
    await joinPolicy.authorize(newPublish,joinCred(newPublish));
    const newRead:JoinRestoreProof={...newJoinBase,actor:recipientNode,action:"read-chunk",index:0,chunkDigest:
        stagedManifest.chunkSHA256s[0]};
    assert.deepEqual(await baseline.readJoinChunk(newRead,joinCred(newRead)),newBody);
    await priorJoin();
    // Fresh old-root permits cannot reuse historical archive access.
    const newTicket='U'.repeat(43),oldApproval={...joinIntent,ticketHash:newTicket};
    await assert.rejects(joinPolicy.approve(oldApproval,{workspace,sourceNode:node,dataset:'all',strategy:
        'logical-merge',graphId:graph,ticketHash:newTicket,expiresAt:now-1,manifestDigest:baselineDigest,receiptDigest:
        joinIntent.receiptDigest,generation:1,keyEpoch:1,signature:'fixture'},{nodeId:recipientNode,fingerprint:
        joinIntent.recipientFingerprint,recoveryFingerprint:recipientRecovery,recoveryPublic:'fixture'},'reviewed'));
    restore(db,beforeCAS);
      restore(envelopeStore.db,beforeEnvelopeCAS);
      backing.clear();
      writes=0;
    // Verify genuine receipt renewal invalidates the exact owner candidate
    // without invalidating the historical physical root or old Join read.
    // Restore only this isolated fixture's row/clock afterward to test the
    // independent pending-head and committed-head transitions below.
    const fixtureBaselineKey='chunk:manifest:'+baselineDigest,fixtureBeforeRenew=store.get(fixtureBaselineKey),fixtureNow=now;
    now+=901_000;
      const renewedAgain=await baseline.renewReceipt(rawBaseline,baselineDigest,oldProof('renew_receipt'));
    assert.notEqual(await sha(JSON.stringify(renewedAgain)),current.baselineCurrentReceiptSHA256);
    assert.equal(await candidate.current(workspace,node,graph),null);
    await assert.rejects(baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',0)));
    assert.equal((await baseline.joinSourceEvidence(workspace,node,'all',graph)).receiptDigest,await sha(JSON.stringify(renewedAgain)));
    assert.equal(await sha(JSON.stringify(await baseline.physicalBaselineEvidence(p))),chain.rootReceiptSHA256);
    store.put(fixtureBaselineKey,fixtureBeforeRenew);
      now=fixtureNow;
    assert.equal((await candidate.current(workspace,node,graph))?.candidateProposalSHA256,proposed.proposalSHA256);
    const delta=new Uint8Array(512).fill(5);
    const raw=JSON.stringify({...chain,generation:2,previousReceiptSHA256:chain.rootReceiptSHA256,cipherBytes:delta.length,cipherSHA256:await sha(delta)});
    const absent=await call('receipt',raw);assert.equal(absent.status,404);assert.equal(absent.headers.get('Wick-Physical-Status'),'absent');
    lose=true;
      assert.equal((await call('publish',raw,delta)).status,403);
      assert.equal(backing.size,1);
      await assert.rejects(rebaselineCurrent());
      assert.equal(await candidate.current(workspace,node,graph),null);
      await assert.rejects(baseline.readChunk(stagedDigest,0,stagedManifest.chunkSHA256s[0],stagedProof('read_chunk',0)));
      await priorJoin();
    runtime=createPhysicalRuntime(env,store,q=>baseline.physicalBaselineEvidence(q),q=>
      baseline.rebaselineBaselineEvidence(q)); // durable state survives worker restart
    // Existing request handler references old instance, but both share durable state.
    assert.equal((await call('receipt',raw)).status,404);
    const accepted=await call('publish',raw,delta);assert.equal(accepted.status,200);
    const receiptBytes=await accepted.text();
    const receipt=JSON.parse(receiptBytes) as {body:string,signature:string};
    assert.equal(receiptBytes,JSON.stringify({body:receipt.body,signature:receipt.signature}));
    assert.equal(await verifyPhysicalReceipt(receipt.body,receipt.signature,privateJWK),true);
    assert.equal(writes,1);
    assert.equal(await (await call('receipt',raw)).text(),JSON.stringify({body:receipt.body,signature:receipt.signature}));
    assert.deepEqual(await (await call('publish',raw,delta)).json(),receipt);assert.equal(writes,1);
    const next=await call('next',JSON.stringify({chain,generation:2}));
    assert.equal(await next.text(),JSON.stringify({entry:{manifest:raw,receipt:{body:receipt.body,signature:receipt.signature}}}));
    assert.equal(await (await call('status',rawChain)).text(),JSON.stringify({generation:2,receiptSHA256:await sha(JSON.stringify(receipt))}));
    assert.deepEqual((await rebaselineCurrent()).head,{generation:2,receiptSHA256:await sha(JSON.stringify(receipt))});
    assert.equal(await candidate.current(workspace,node,graph),null);
      await assert.rejects(baseline.commit(stagedDigest,stagedProof('commit')));
      await priorJoin();
    consumed=false;
      assert.equal(await signRebaselineApproval(reviewed,ownerProof,nonce,witness,signerEnv,candidate.current,consume,
      signerOptions),null);
      assert.equal(consumed,false);
    const read=await call('read',raw);assert.deepEqual(new Uint8Array(await read.arrayBuffer()),delta);
    assert.equal((await call('read',raw,undefined,'other')).status,403);
    const over=new Uint8Array(1025),tooLarge=JSON.stringify({...chain,generation:3,previousReceiptSHA256:await sha(JSON.stringify(receipt)),cipherBytes:over.length,cipherSHA256:await sha(over)});
    assert.equal((await call('publish',tooLarge,over)).status,403);
    const nextDelta=new Uint8Array([1,2,3]),rawNext=JSON.stringify({...chain,generation:3,previousReceiptSHA256:await sha(JSON.stringify(receipt)),cipherBytes:nextDelta.length,cipherSHA256:await sha(nextDelta)});
    assert.equal((await call('publish',rawNext,nextDelta)).status,200);
    assert.equal(backing.size,2);
    active=false;
      await assert.rejects(rebaselineCurrent());
      assert.equal((await call('read',raw)).status,403);
      assert.equal((await call('receipt',raw)).status,403);
  }finally{db.close();
      envelopeStore.db.close();}
});

test('machine physical responses reject malformed RPC shapes and wrong signed scope',async()=>{
  const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',
    keyEpoch:1,graphId:graph,rootReceiptSHA256:'e'.repeat(64),policyEpoch:1};
  const rawChain=JSON.stringify(chain);
  const data=new Uint8Array([1]);
  const raw=JSON.stringify({...chain,generation:2,previousReceiptSHA256:chain.rootReceiptSHA256,
    cipherBytes:data.length,cipherSHA256:await sha(data)});
  const body=physicalReceiptBody(await sha(raw),parsePhysicalManifest(raw));
  const receipt={body,signature:'A'.repeat(86)};
  let head:unknown={receiptSHA256:chain.rootReceiptSHA256,generation:1};
  let result:unknown=reordered(receipt);
  let delivery:unknown={receipt:reordered(receipt),manifest:raw};
  const rpc:PhysicalDeltaRPC={
    initialize:async()=>head as Awaited<ReturnType<PhysicalDeltaRPC['initialize']>>,
    status:async()=>head as Awaited<ReturnType<PhysicalDeltaRPC['status']>>,
    receipt:async()=>result as Awaited<ReturnType<PhysicalDeltaRPC['receipt']>>,
    publish:async()=>result as Awaited<ReturnType<PhysicalDeltaRPC['publish']>>,
    next:async()=>delivery as Awaited<ReturnType<PhysicalDeltaRPC['next']>>,
    read:async()=>data,
  };
  const http=privatePhysicalDeltaHTTP('https://machine.test/v1/physical-delta',rpc,workspace);
  async function call(op:string,payload:string,bytes?:Uint8Array){
    const action=({initialize:'initialize_physical_delta',status:'physical_delta_status',next:'physical_delta_next'} as Record<string,string>)[op]??op;
    const intent=JSON.stringify({action,workspace,actor_node:node,manifestSHA256:await sha(payload)});
    const to64=(v:string)=>Buffer.from(v).toString('base64url');
    const cred={nodeId:node,token:intent,sequence:1,proof:'A'.repeat(86)};
    const content=bytes??enc.encode(payload);
    return http(new Request('https://machine.test/v1/physical-delta/'+op,{method:op==='publish'?'PUT':'POST',
      headers:{'content-type':bytes?'application/octet-stream':'application/json','content-length':String(content.length),
        'Wick-Physical-Intent':to64(intent),'Wick-Physical-Credential':to64(JSON.stringify(cred)),
        ...(bytes?{'Wick-Physical-Manifest':to64(payload)}:{})},body:content}));
  }
  assert.equal(await (await call('initialize',rawChain)).text(),JSON.stringify({generation:1,receiptSHA256:chain.rootReceiptSHA256}));
  assert.throws(()=>canonicalPhysicalChain(reordered(chain)));
  assert.deepEqual(orderedPhysicalRPCChain(reordered(chain)),chain);
  for(const invalid of [{...chain,extra:true},{...chain,graphId:[graph]},
    {...chain,keyEpoch:'1'},{...chain,keyId:undefined}]){
    assert.throws(()=>orderedPhysicalRPCChain(invalid));
  }
  assert.throws(()=>parsePhysicalManifest(raw.replace('"previousReceiptSHA256":"'+chain.rootReceiptSHA256+'"',
    '"previousReceiptSHA256":["'+chain.rootReceiptSHA256+'"]')));
  for(const invalid of [null,{generation:1},{generation:1,receiptSHA256:graph},
    {generation:0,receiptSHA256:graph},{generation:1.5,receiptSHA256:graph},
    {generation:Number.MAX_SAFE_INTEGER+1,receiptSHA256:graph},{generation:'1',receiptSHA256:graph},
    {generation:1,receiptSHA256:chain.rootReceiptSHA256,extra:true}]){
    head=invalid;assert.equal((await call('status',rawChain)).status,403);
  }
  const nextRaw=JSON.stringify({chain,generation:2});
  assert.equal(await (await call('next',nextRaw)).text(),JSON.stringify({entry:{manifest:raw,receipt}}));
  assert.equal(await (await call('receipt',raw)).text(),JSON.stringify(receipt));
  assert.equal(await (await call('publish',raw,data)).text(),JSON.stringify(receipt));
  delivery=null;assert.equal(await (await call('next',nextRaw)).text(),'{"entry":null}');
  result=null;assert.equal((await call('receipt',raw)).status,404);
  for(const invalid of [{body},{...receipt,extra:true},{...receipt,body:body+' '},
    {...receipt,signature:'A'.repeat(85)+'B'},{...receipt,signature:'A'.repeat(85)}]){
    result=invalid;assert.equal((await call('receipt',raw)).status,403);
    assert.equal((await call('publish',raw,data)).status,403);
  }
  for(const invalid of [{manifest:raw,receipt,extra:true},{manifest:raw,receipt:{...receipt,body:body+' '}},
    {manifest:raw.replace('"generation":2','"generation":3'),receipt},
    {manifest:raw.replace('"keyId":"delta"','"keyId":"other"'),receipt}]){
    delivery=invalid;assert.equal((await call('next',nextRaw)).status,403);
  }
});

test('machine initialization requires both separate authorities unless explicitly combined',async()=>{
  const chain:PhysicalChain={workspace,sender:node,receiver:node,dataset:'sqlite-db',keyId:'delta',
    keyEpoch:1,graphId:graph,rootReceiptSHA256:'e'.repeat(64),policyEpoch:1};
  const {db,store}=storeFixture();
  const calls:string[]=[];
  let proof=true,root=true,current=true,combined=true,revokeBeforeCommit=false;
  const d={
    store,
    authenticate:async()=>{calls.push('proof');return proof;},
    approveRoot:async()=>{calls.push('root');return root;},
    authorize:async()=>{calls.push('current');return current;},
    storeAndVerify:async()=>{throw Error('unexpected storage');},
    sign:async()=>{throw Error('unexpected sign');},
    verifySignature:async()=>false,
  };
  try{
    const legacy=createPhysicalAuthority(d);
    current=false;
    await assert.rejects(legacy.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','root','current']);
    assert.equal(store.list('physical:chain:',10).length,0);
    root=false;current=true;
    await assert.rejects(legacy.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','root']);
    assert.equal(store.list('physical:chain:',10).length,0);
    const authority=createPhysicalAuthority({...d,authorizeRootAndCurrent:async()=>{
      calls.push('combined');
      if(revokeBeforeCommit)authority.revoke(chain);
      return combined;
    }});
    proof=false;await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof']);
    proof=true;combined=false;await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined']);
    assert.equal(store.list('physical:chain:',10).length,0);
    combined=true;
    const expected={generation:1,receiptSHA256:chain.rootReceiptSHA256};
    assert.deepEqual(await authority.ensureInitialized(chain,'proof'),expected);
    assert.deepEqual(calls.splice(0),['proof','combined']);
    const before=JSON.stringify(store.list('physical:chain:',10));
    assert.deepEqual(await authority.ensureInitialized(chain,'proof'),expected);
    assert.deepEqual(calls.splice(0),['proof','combined']);
    assert.equal(JSON.stringify(store.list('physical:chain:',10)),before);
    await assert.rejects(authority.ensureInitialized({...chain,policyEpoch:2},'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined']);
    revokeBeforeCommit=true;
    await assert.rejects(authority.ensureInitialized(chain,'proof'));
    revokeBeforeCommit=false;
    await assert.rejects(authority.ensureInitialized(chain,'proof'));
    assert.deepEqual(calls.splice(0),['proof','combined','proof','combined']);
  }finally{db.close();}
});

test("physical delta mirror reader: only an approved live mirror may read the source chain",async()=>{
  const {createPhysicalAuthority}=await import("./physical-delta-authority.ts");
  const calls:string[]=[];
  const store={atomic:(f:any)=>f(store),get:()=>undefined,put:()=>{},remove:()=>{},list:()=>[]} as any;
  const mk=(mirrorReader?:any)=>createPhysicalAuthority({store,approveRoot:async()=>true,authorize:async()=>true,
    authenticate:async(actor:string)=>{calls.push(actor);return true;},storeAndVerify:async()=>{throw Error("unused");},
    sign:async()=>"",verifySignature:async()=>true,...(mirrorReader?{mirrorReader}:{})} as any);
  const chain={workspace:"lab",sender:"source-a",receiver:"source-a",dataset:"sqlite-db",keyId:"delta-key",keyEpoch:1,graphId:"a".repeat(64),rootReceiptSHA256:"b".repeat(64),policyEpoch:1};
  // No mirror reader configured: a different actor is refused with a reason, before authentication.
  await assert.rejects(mk().next(chain as any,2,{},"mirror-b"),/physical_mirror_not_allowed/);
  await assert.rejects(mk(async()=>false).next(chain as any,2,{},"mirror-b"),/physical_mirror_not_allowed/);
  assert.deepEqual(calls,[]);
  // Approved mirror authenticates as itself (then the chain head check applies).
  await assert.rejects(mk(async(w:string,a:string)=>w==="lab"&&a==="mirror-b").next(chain as any,2,{},"mirror-b"));
  assert.deepEqual(calls,["mirror-b"]);
});
