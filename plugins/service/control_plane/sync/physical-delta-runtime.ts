import type {RebaselineBlockedStage} from "./rebaseline-owner-view.ts";
// Private coordinator composition, using the existing workspace SQLite DO.
import type {Store} from '../worker/src/types.ts';
import type {EnvelopeScope} from './key-envelope-contract.ts';
import {parseEnvelopeScope} from './key-envelope-contract.ts';
import type {PhysicalChain,PhysicalDelta,StorageEvidence} from './physical-delta-authority.ts';
import {createPhysicalAuthority,parsePhysicalManifest,physicalPolicyStorageKey,
    physicalActivationReady,orderedPhysicalRPCChain} from './physical-delta-authority.ts';
import type {PhysicalDeltaPolicy} from './physical-delta-policy.ts';
import {equalPhysical,verifySignedPhysicalPolicy,parsePhysicalPolicy,physicalHex} from './physical-delta-policy.ts';
const deny=()=>Error('physical_delta_unavailable');
type Operation='publish'|'read';
type Lease={raw:string,op:Operation,expires:number};
const leaseKey=(lease:string)=>'physical:lease:'+lease;
const policyKey=physicalPolicyStorageKey;
export interface PhysicalRuntimeEnv {
  WORKSPACE_ID:string;
  // Approved read-only mirrors (join restore policy: shared key released, not revoked).
  PHYSICAL_DELTA_MIRROR_ENABLED?:string;
  JOIN_REGISTRY?:{getByName(workspace:string):{sharedKeyMirror?(node:string):Promise<boolean>}};
  PHYSICAL_DELTA_ENABLED?:string;
  PHYSICAL_DELTA_POLICY_PUBLIC_JWK?:string;
  SYNC_AUTHORITY_GRAPH_ID?:string;
  SYNC_AUTHORITY_STATUS_MODE?:string;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
  KEY_ENVELOPE_POLICY_MANAGER?:{initialApproved(scope:unknown):Promise<boolean>};
  KEY_ENVELOPE_READINESS?:{
    resolveCommitted(scope:Omit<EnvelopeScope,'recoveryFingerprint'|'envelopeSHA256'>):Promise<EnvelopeScope|null>;
    verifyReplica?(scope:EnvelopeScope):Promise<boolean>;
  };
  PHYSICAL_DELTA_STORAGE?:{
    put(raw:string,lease:string,bytes:Uint8Array):Promise<StorageEvidence>;
    read(raw:string,lease:string):Promise<Uint8Array>;
  };
  PHYSICAL_DELTA_SIGNER?:{
    sign(body:string):Promise<string>;
    verify(body:string,signature:string):Promise<boolean>;
    verifyRoot(receipt:unknown):Promise<boolean>;
  };
}
type RebaselineBaselineEvidence={root:unknown;
    current:unknown;
    workspaceRecoveryFingerprint:string;
    workspaceRecoveryEnvelopeSHA256:string};
export function createPhysicalRuntime(env:PhysicalRuntimeEnv,store:Store,baseline:(p:PhysicalDeltaPolicy)=>
  Promise<unknown>,readRebaselineBaseline?:(p:PhysicalDeltaPolicy,observe?:(stage:RebaselineBlockedStage)=>void)=>Promise<RebaselineBaselineEvidence>,
  localReadiness?:PhysicalRuntimeEnv["KEY_ENVELOPE_READINESS"]){
  const readiness=localReadiness??env.KEY_ENVELOPE_READINESS;
  async function policy(c:PhysicalChain){
    if(env.PHYSICAL_DELTA_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||
      c.workspace!==env.WORKSPACE_ID||c.graphId!==env.SYNC_AUTHORITY_GRAPH_ID||!env.SYNC_NODE_IDENTITY||
      !readiness?.verifyReplica||!env.PHYSICAL_DELTA_STORAGE||!env.PHYSICAL_DELTA_SIGNER)throw deny();
    const durable=store.get<unknown>(policyKey(c));
    if(!durable)throw deny();
    const p=await verifySignedPhysicalPolicy(durable,env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK);
    if(!equalPhysical(p.chain,c)||!physicalActivationReady(store,c))throw deny();
    return p;
  }
  async function eligiblePhysicalPolicy(raw:unknown){
    try{
      const p=parsePhysicalPolicy(raw),c=p.chain,now=Math.floor(Date.now()/1000);
      if(env.PHYSICAL_DELTA_ENABLED!=='true'||env.SYNC_AUTHORITY_STATUS_MODE!=='production'||
        c.workspace!==env.WORKSPACE_ID||c.graphId!==env.SYNC_AUTHORITY_GRAPH_ID||!env.SYNC_NODE_IDENTITY||!env.PHYSICAL_DELTA_SIGNER||
        now<p.issuedAt||now>=p.expiresAt||
        await env.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(c.workspace,c.sender)!==true)return false;
      const root=await baseline(p);
      if(!root||await env.PHYSICAL_DELTA_SIGNER.verifyRoot(root)!==true)return false;
      const prior=store.get<{policy:unknown,signature:string}>(policyKey(c));
      return !prior||equalPhysical(parsePhysicalPolicy(prior.policy),p);
    }catch{return false;}
  }
  // Private DO-only CAS, called by the reviewed passkey-authorized owner
  // signer. No machine or Storage callable manager. Installing a signature
  // does not indicate delta envelope publication or ready state.
  async function installPhysicalPolicy(raw:unknown,signature:unknown){
    try{
      const p=await verifySignedPhysicalPolicy({policy:raw,signature},env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK),c=p.chain;
      if(!await eligiblePhysicalPolicy(p)||!env.KEY_ENVELOPE_POLICY_MANAGER)return false;
      const wanted={purpose:'delta',workspace:c.workspace,dataset:c.dataset,sender:c.sender,receiver:c.receiver,keyId:c.keyId,keyEpoch:c.keyEpoch,recoveryFingerprint:p.recoveryFingerprint,envelopeSHA256:p.deltaEnvelopeSHA256};
      if(await env.KEY_ENVELOPE_POLICY_MANAGER.initialApproved(wanted)!==true||!await eligiblePhysicalPolicy(p))return false;
      const canonical={policy:p,signature};
      return store.atomic(tx=>{
        const prior=tx.get<{policy:unknown;signature:string}>(policyKey(c));
        if(prior)return equalPhysical(parsePhysicalPolicy(prior.policy),p);
        tx.put(policyKey(c),canonical);
        return true;
      });
    }catch{return false;}
  }
  // Same exact delta check used by normal mutation/status authorization and
  // the private rebaseline proof composition. Each replica independently
  // verifies committed scope before and after provider byte readback.
  async function authorizeDelta(c:PhysicalChain,p:PhysicalDeltaPolicy){
    const identity=env.SYNC_NODE_IDENTITY!,key=readiness!;
      const query={purpose:'delta' as const,workspace:c.workspace,dataset:c.dataset,sender:c.sender,receiver:c.receiver,keyId:c.keyId,keyEpoch:c.keyEpoch};
      const wanted={...query,recoveryFingerprint:p.recoveryFingerprint,envelopeSHA256:p.deltaEnvelopeSHA256};
      const envelope=parseEnvelopeScope(await key.resolveCommitted(query));
      if(!equalPhysical(envelope,wanted)||await key.verifyReplica!(envelope)!==true)return false;
      return equalPhysical(parseEnvelopeScope(await key.resolveCommitted(query)),wanted)&&await identity.isProofRegisteredAndNotRevoked(c.workspace,c.sender)===true;
  }
  async function authorize(c:PhysicalChain){
    try{
      const p=await policy(c),identity=env.SYNC_NODE_IDENTITY!;
      if(await identity.isProofRegisteredAndNotRevoked(c.workspace,c.sender)!==true)return false;
      const root=await baseline(p);
      if(!root||await env.PHYSICAL_DELTA_SIGNER!.verifyRoot(root)!==true)return false;
      return await authorizeDelta(c,p);
    }catch{return false;}
  }
  async function authenticate(actor:string,intent:string,credential:unknown){
    try {
      if(!credential||typeof credential!=='object'||Object.keys(credential).length!==4)return false;
      const c=credential as Record<string,unknown>,i=JSON.parse(intent);
      if(c.nodeId!==actor||i.actor_node!==actor||i.workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||
        typeof c.token!=='string'||!Number.isSafeInteger(c.sequence)||Number(c.sequence)<1||typeof c.proof!=='string'||c.proof.length!==86)return false;
      const result=await env.SYNC_NODE_IDENTITY.authenticateIntent(i.workspace,actor,c.token,c.sequence,c.proof,intent);
      return result?.workspace===i.workspace&&result?.nodeId===actor;
    }catch{return false;}
  }
  async function withLease<T>(m:PhysicalDelta,op:Operation,fn:(raw:string,id:string)=>Promise<T>){
    const raw=JSON.stringify(m),lease=crypto.randomUUID();
    store.atomic(tx=>{
      const entries=tx.list<Lease>('physical:lease:',256);
      let active=0;
      for(const [k,v] of entries){if(v.expires<=Date.now())tx.remove(k);else active++;}
      if(active>=16||entries.length>=256)throw deny();
      tx.put(leaseKey(lease),{raw,op,expires:Date.now()+30000} satisfies Lease);
    });
    try{return await fn(raw,lease);}finally{store.remove(leaseKey(lease));}
  }
  const authority=createPhysicalAuthority({
    store,approveRoot:authorize,authorize,authenticate,
    mirrorReader:env.PHYSICAL_DELTA_MIRROR_ENABLED==="true"&&env.JOIN_REGISTRY?async(workspace,actor,chain)=>
      workspace===env.WORKSPACE_ID&&actor!==chain.sender&&await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,actor)===true&&
      await env.JOIN_REGISTRY!.getByName(workspace).sharedKeyMirror?.(actor)===true:undefined,
    // authorize itself checks the signed policy, original verified receipt,
    // exact envelope replica/re-resolution and both device liveness fences.
    // No second identical graph traversal on an authenticated initialize.
    authorizeRootAndCurrent:async c=>{
      if(await authorize(c)!==true)return false;
      // Recheck the local signed policy after the remote checks, including
      // expiration. This is a local read/verification, not another RPC.
      try{await policy(c);return true;}catch{return false;}
    },
    maxBytes:async c=>(await policy(c)).maxCipherBytes,
    storeAndVerify:(_object,body,manifest)=>withLease(manifest,'publish',(raw,lease)=>env.PHYSICAL_DELTA_STORAGE!.put(raw,lease,body)),
    readAndVerify:(_object,manifest)=>withLease(manifest,'read',(raw,lease)=>env.PHYSICAL_DELTA_STORAGE!.read(raw,lease)),
    sign:body=>env.PHYSICAL_DELTA_SIGNER!.sign(body),
    verifySignature:(body,signature)=>env.PHYSICAL_DELTA_SIGNER!.verify(body,signature),
  });
  async function authorizePhysicalStorage(lease:string,raw:string,op:Operation){
    try{
      if(typeof lease!=='string'||!/^[a-f0-9-]{36}$/u.test(lease)||!['publish','read'].includes(op))return false;
      parsePhysicalManifest(raw);
      const saved=store.get<Lease>(leaseKey(lease));
      if(!saved||saved.expires<=Date.now()||saved.raw!==raw||saved.op!==op)return false;
      if(await authority.authorizedStorage(raw,op)!==true)return false;
      return equalPhysical(saved,store.get<Lease>(leaseKey(lease)))&&saved.expires>Date.now();
    }catch{return false;}
  }
  // Internal composition only. Caller supplies the same ChunkProgress
  // registry's independently verified baseline evidence, never request data.
  async function rebaselineCurrent(c:PhysicalChain,observe:(stage:RebaselineBlockedStage)=>void=()=>{}){
    if(!readRebaselineBaseline)throw deny();
    observe("physical-policy");
    c=orderedPhysicalRPCChain(c);
    const readBaseline=readRebaselineBaseline;
    const p=await policy(c),durable=store.get<unknown>(policyKey(c));
    let evidence:RebaselineBaselineEvidence|undefined;
    const verifyReceipts=async(fresh:RebaselineBaselineEvidence)=>{
      observe("signed-root-receipt");
      if(!fresh||await env.PHYSICAL_DELTA_SIGNER!.verifyRoot(fresh.root)!==true||
          await physicalHex(JSON.stringify(fresh.root))!==c.rootReceiptSHA256)throw deny();
      observe("signed-current-receipt");
      if(await env.PHYSICAL_DELTA_SIGNER!.verifyRoot(fresh.current)!==true)throw deny();
    };
    // Compose independently verified historical/current root, workspace
    // replica, delta replica and liveness in the head's before/after proof
    // callbacks. No evidence reused across requests; both full passes stay.
    observe("physical-head");
    const head=await authority.rebaselineHeadWithEvidence(c,async exactChain=>{
      if(!equalPhysical(exactChain,c)||!equalPhysical(await policy(c),p)||
         !equalPhysical(store.get<unknown>(policyKey(c)),durable)||
         await env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(c.workspace,c.sender)!==true)throw deny();
      observe("physical-head");
      if(await authorizeDelta(c,p)!==true)throw deny();
      // Reverify the first receipt bytes before the final baseline read,
      // then require those exact signed bytes in the fresh evidence. This
      // preserves dynamic signer-pin verification and leaves the final
      // local baseline/receipt fence after delta and signer remote calls.
      if(evidence)await verifyReceipts(evidence);
      const fresh=await readBaseline(p,observe);
      if(!evidence)await verifyReceipts(fresh);
      observe("current-recheck");
      if(!equalPhysical(await policy(c),p)||!equalPhysical(store.get<unknown>(policyKey(c)),durable)||
         (evidence!==undefined&&!equalPhysical(fresh,evidence)))throw deny();
      evidence=fresh;
    });
    if(!evidence)throw deny();
    return {physicalPolicy:durable,head,baselineCurrentReceiptSHA256:
        await physicalHex(JSON.stringify(evidence.current)),workspaceRecoveryFingerprint:
        evidence.workspaceRecoveryFingerprint,workspaceRecoveryEnvelopeSHA256:evidence.workspaceRecoveryEnvelopeSHA256};
  }
  return {...authority,authorizePhysicalStorage,installPhysicalPolicy,eligiblePhysicalPolicy,rebaselineCurrent};
}
