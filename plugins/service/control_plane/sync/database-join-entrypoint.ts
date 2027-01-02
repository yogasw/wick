import {rebaselinePairAllowed} from './rebaseline-same-node.ts';
import {decodeRebaselineRPC,orderedRebaselineRPCApproval,orderedRebaselineRPCActivation,orderedRebaselineRPCValidationAccess} from "./rebaseline-rpc.ts";
import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createPrivateDatabaseJoinAuthority} from './database-join-authority.ts';
import type {PrivateJoinDeps} from './database-join-authority.ts';
import {createJoinR2RestorePolicy} from './join-r2-restore-policy.ts';
import type {JoinRestoreIntent,JoinRestoreProof,JoinRestoreAccess,JoinRestorePreview} from './join-r2-restore-policy.ts';
import type {JoinSourceEvidence} from './logical-policy.ts';
import type {DatabaseJoinDecision,JoinRecipient,JoinIssueIntent,JoinOwnerProof,JoinResumeIntent} from '../worker/src/database-join.ts';
import {activeRebaselineJoinScope,matchesActiveRebaselineJoinPin} from "./rebaseline-source-provisioning.ts";
import type {JoinSuccessorIntent} from "../worker/src/join-successor.ts";
import {createRebaselineValidationAuthority} from './rebaseline-validation-authority.ts';
import type {ValidationAuthorityDeps,StagedValidationAccess} from './rebaseline-validation-authority.ts';
import {signRebaselineValidationPermit} from './rebaseline-validation.ts';
import {verifyCurrentRebaselineApproval} from './rebaseline-approval.ts';
import type {SignedRebaselineApproval} from './rebaseline-approval.ts';
import type {SignedRebaselineActivation} from './rebaseline-activation.ts';
import type {OwnerPolicyStepUpState} from './owner-policy-stepup-entrypoint.ts';
import type {ChunkProgressRegistry} from './chunk-progress-entrypoint.ts';
type AssignmentRef={operationId:string;
    proposalSHA256:string;
    expiresAt:number};
interface Env {
 REBASELINE_OWNER_APPROVAL_ENABLED?:string;
   REBASELINE_SOURCE_NODE_ID?:string;
   REBASELINE_VALIDATOR_NODE_ID?:string;
   REBASELINE_AUTO_APPROVE?:string;
   REBASELINE_SAME_NODE_VALIDATION?:string;
   PHYSICAL_DELTA_POLICY_PUBLIC_JWK?:string;
 OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState>;
   CHUNK_PROGRESS?:DurableObjectNamespace<ChunkProgressRegistry>;
 WORKSPACE_ID:string; JOIN_GRAPH_ID?:string; JOIN_MODE?:string; JOIN_SIGNING_JWK?:string;
 JOIN_REGISTRY?:DurableObjectNamespace<JoinAuthorityRegistry>;
 JOIN_SOURCE_TRUST_SIGNER?:{sign:NonNullable<PrivateJoinDeps["signSourceTrust"]>;
     resume?:NonNullable<PrivateJoinDeps["signResumeSourceTrust"]>;
     successor?:NonNullable<PrivateJoinDeps["signSuccessorSourceTrust"]>};
 JOIN_PASSKEY_REQUIRED?:string;
   JOIN_INVITATION_AUTHORIZATION?:{consume(i:JoinResumeIntent|JoinRestoreIntent|JoinSuccessorIntent,p:JoinOwnerProof):Promise<boolean>};
 JOIN_OWNER_POLICY?:{verifyOwner:PrivateJoinDeps['verifyOwner']};
 JOIN_SOURCE_CUSTODY?:{strategyReady:PrivateJoinDeps['strategyReady'];verifiedSource:PrivateJoinDeps['verifiedSource']};
 JOIN_R2_RESTORE_ENABLED?:string;
 WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string;
 WORKSPACE_RECOVERY_RELEASE_ENABLED?:string;
 WORKSPACE_RECOVERY_REWRAPPER?:{rewrap(intent:JoinRestoreIntent,signature:string,recipientPublic:string,
     historicalReservation?:string,opts?:{sharedKeyEpoch?:number}):Promise<{body:Uint8Array;
       schemaDigest:string;workspaceKey?:Uint8Array;workspaceKeyEpoch?:number}>;
     rebaselineReady?():Promise<boolean>;
     rewrapRebaseline?(approval:unknown,evidence:unknown):Promise<Uint8Array>};
 JOIN_SOURCE_BASELINE_EVIDENCE?:{evidence(workspace:string,source:string,dataset:string,graph:string):Promise<JoinSourceEvidence|null>};
 JOIN_R2_CHUNK_EVIDENCE?:{committedChunk(intent:JoinRestoreIntent,index:number,digest:string):Promise<boolean>};
 JOIN_RECIPIENT_IDENTITY?:{verifyRecipient:PrivateJoinDeps['verifyRecipient'];
     rebaselineValidatorIdentity?(workspace:string,source:string,validator:string,graph:string):Promise<unknown>;
 recordRebaselineAssignment?(workspace:string,source:string,validator:string,graph:string,ref:AssignmentRef):Promise<boolean>;
 clearRebaselineAssignment?(workspace:string,source:string,validator:string,graph:string,ref:AssignmentRef):Promise<boolean>};
 SYNC_NODE_IDENTITY?:{authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;isProofRegisteredAndNotRevoked?(workspace:string,node:string):Promise<boolean>};
}
function successorDependencies(env: Env, graphId: string): Partial<PrivateJoinDeps> {
  if (
    env.REBASELINE_OWNER_APPROVAL_ENABLED !== 'true' ||
    env.JOIN_PASSKEY_REQUIRED !== 'true' ||
    !env.JOIN_INVITATION_AUTHORIZATION ||
    typeof env.JOIN_SOURCE_TRUST_SIGNER?.successor !== 'function' ||
    !env.OWNER_POLICY_STEPUP_STATE ||
    !env.JOIN_SOURCE_BASELINE_EVIDENCE
  )
    return {}
  return {
    verifySuccessorOwner: (i, p) => env.JOIN_INVITATION_AUTHORIZATION!.consume(i, p),
    signSuccessorSourceTrust: (...a) => env.JOIN_SOURCE_TRUST_SIGNER!.successor!(...a),
    successorCurrent: async (old, r) => {
      if (
        old.workspace !== env.WORKSPACE_ID ||
        old.sourceNode !== env.REBASELINE_SOURCE_NODE_ID ||
        r.nodeId !== env.REBASELINE_VALIDATOR_NODE_ID ||
        old.graphId !== graphId
      )
        return null
      const e = await env.JOIN_SOURCE_BASELINE_EVIDENCE!.evidence(
        old.workspace,
        old.sourceNode,
        old.dataset,
        old.graphId,
      )
      return e &&
        matchesActiveRebaselineJoinPin(
          e,
          await env
            .OWNER_POLICY_STEPUP_STATE!.getByName(old.workspace)
            .activeRebaselineJoinPin(activeRebaselineJoinScope(e)),
        )
        ? e
        : null
    },
  }
}
function verifiedGraph(env:Env){const g=env.JOIN_GRAPH_ID;if(env.JOIN_MODE!=='reviewed'||!env.WORKSPACE_ID||typeof g!=='string'||!/^[a-f0-9]{64}$/u.test(g)||!env.JOIN_OWNER_POLICY||!env.JOIN_SOURCE_CUSTODY||!env.JOIN_RECIPIENT_IDENTITY||!env.SYNC_NODE_IDENTITY||!env.JOIN_SIGNING_JWK)throw Error('join_authority_unconfigured');return g;}
export class JoinAuthorityRegistry extends DurableObject<Env>{
 #authority:Promise<ReturnType<typeof createPrivateDatabaseJoinAuthority>>;
 #restore?:ReturnType<typeof createJoinR2RestorePolicy>;
 #restoreSigning?:Promise<CryptoKey>;
 #validation?:Promise<ReturnType<typeof createRebaselineValidationAuthority>|null>;
 #validationIdentity?:Pick<ValidationAuthorityDeps,"identity"|"live">;
 constructor(ctx:DurableObjectState,env:Env){super(ctx,env);
     const graphId=verifiedGraph(env);
     this.#authority=(async()=>{const jwk=JSON.parse(env.JOIN_SIGNING_JWK!) as JsonWebKey;
       if(jwk.kty!=='EC'||jwk.crv!=='P-256'||!jwk.x||!jwk.y||!jwk.d)throw Error('join_authority_unconfigured');
       const signingKey=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
       const {kty,crv,x,y}=jwk;
       const verificationKey=await crypto.subtle.importKey('jwk',{kty,crv,x,y},{name:'ECDSA',namedCurve:'P-256'},false,
       ['verify']);
       return createPrivateDatabaseJoinAuthority({store:new SQLiteStore(ctx.storage),graphId,signingKey,verificationKey,
         now:Date.now,signSourceTrust:env.JOIN_SOURCE_TRUST_SIGNER?(...a)=>env.JOIN_SOURCE_TRUST_SIGNER!.sign(...a):
         undefined,verifyResumeOwner:env.JOIN_PASSKEY_REQUIRED==="true"&&env.JOIN_INVITATION_AUTHORIZATION?(i,p)=>
         i.workspace===env.WORKSPACE_ID?env.JOIN_INVITATION_AUTHORIZATION!.consume(i,p):Promise.resolve(false):undefined,
         ...successorDependencies(env,graphId),signResumeSourceTrust:env.JOIN_PASSKEY_REQUIRED==="true"&&
         typeof env.JOIN_SOURCE_TRUST_SIGNER?.resume==="function"?(...a)=>env.JOIN_SOURCE_TRUST_SIGNER!.resume!(...a):
         undefined,strategyReady:s=>env.JOIN_SOURCE_CUSTODY!.strategyReady(s),verifyOwner:(i,p)=>
         i.workspace===env.WORKSPACE_ID?env.JOIN_OWNER_POLICY!.verifyOwner(i,p):Promise.resolve(false),verifiedSource:(i,
         e)=>env.JOIN_SOURCE_CUSTODY!.verifiedSource(i,e),verifyRecipient:(d,r)=>
         env.JOIN_RECIPIENT_IDENTITY!.verifyRecipient(d,r),observeRestoreRow:this.#restore?(tx,d,r)=>
         this.#restore!.ownerRowObservation(tx,d,r):undefined,
 successorPreview:this.#restore&&env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"?
   (d,r)=>d.sourceNode===env.REBASELINE_SOURCE_NODE_ID&&r.nodeId===env.REBASELINE_VALIDATOR_NODE_ID?
     this.#restore!.successorPreviewEvidence(d,r):Promise.resolve(null):undefined,
 observeRestoreRenewal:this.#restore?(tx,d,r)=>this.#restore!.ownerRenewalCandidate(tx,d,r):undefined,
   authenticateChallenge:async(workspace,node,intent,credential)=>{if(workspace!==env.WORKSPACE_ID||!credential||
     typeof credential!=='object')return false;
     const c=credential as Record<string,unknown>;
     if(c.nodeId!==node)return false;
     const a=await env.SYNC_NODE_IDENTITY!.authenticateIntent(workspace,node,c.token,c.sequence,c.proof,intent);
     return a?.workspace===workspace&&a.nodeId===node;
     }})})();
 if(env.JOIN_R2_RESTORE_ENABLED==='true'&&env.JOIN_PASSKEY_REQUIRED==='true'&&env.JOIN_INVITATION_AUTHORIZATION&&env.JOIN_SOURCE_BASELINE_EVIDENCE&&env.JOIN_R2_CHUNK_EVIDENCE&&typeof env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked==='function'){
  this.#restoreSigning=crypto.subtle.importKey('jwk',JSON.parse(env.JOIN_SIGNING_JWK!),{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  this.#restore=createJoinR2RestorePolicy({
   store:new SQLiteStore(ctx.storage),workspace:env.WORKSPACE_ID,graphId,now:Date.now,workspaceRecoveryEnabled:env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true",
   verifyOwner:(i,p)=>env.JOIN_INVITATION_AUTHORIZATION!.consume(i,p as JoinOwnerProof),
   rewrapWorkspace:env.WORKSPACE_RECOVERY_RELEASE_ENABLED==="true"&&env.WORKSPACE_RECOVERY_REWRAPPER?(i,s,p,r,o)=>
     env.WORKSPACE_RECOVERY_REWRAPPER!.rewrap(i,s,p,r,o??{}):undefined,
   signPermit:async body=>{const signed=await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},await this.#restoreSigning!,new TextEncoder().encode(body));return btoa(String.fromCharCode(...new Uint8Array(signed))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');},
   authenticatePoll:async(w,n,c,ticketHash)=>{
    if(!c||typeof c!=='object'||Array.isArray(c)||Object.keys(c).length!==4)return false;
    const cred=c as Record<string,unknown>;
    if(cred.nodeId!==n||w!==env.WORKSPACE_ID)return false;
    const a=await env.SYNC_NODE_IDENTITY!.authenticateIntent(w,n,cred.token,cred.sequence,cred.proof,JSON.stringify({action:'join_r2_poll',workspace:w,actor_node:n,...(ticketHash?{ticketHash}:{})}));
    return a?.workspace===w&&a.nodeId===n;
   },
   verifiedPossession:async(d,r)=>(await this.#authority).verifiedPossession(d,r),
   sourceEvidence:(w,s,d,g)=>env.JOIN_SOURCE_BASELINE_EVIDENCE!.evidence(w,s,d,g),
   successorRestore:env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"?(actor,ticket)=>(this.#authority).then(a=>
     a.successorRestoreAuthorization(actor,ticket)):undefined,
   historicalSourceEvidence:env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&env.CHUNK_PROGRESS?(i,s)=>
     env.CHUNK_PROGRESS!.getByName(env.WORKSPACE_ID).historicalSourceEvidence(i,s):undefined,
   live:(w,n)=>env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked!(w,n),
   committedChunk:(i,n,h)=>env.JOIN_R2_CHUNK_EVIDENCE!.committedChunk(i,n,h),
   authenticate:async(p,c)=>{
    if(!c||typeof c!=='object'||Array.isArray(c)||Object.keys(c).length!==4)return false;
    const cred=c as Record<string,unknown>;
    if(cred.nodeId!==p.actor)return false;
    const canonical={action:'join_r2_'+p.action.replaceAll('-','_'),workspace:env.WORKSPACE_ID,actor_node:p.actor,ticketHash:p.ticketHash,manifestDigest:p.manifestDigest,recipientNode:p.recipientNode,...(p.envelopeDigest!==undefined?{envelopeDigest:p.envelopeDigest}:{}),...(p.schemaDigest!==undefined?{schemaDigest:p.schemaDigest}:{}),...(p.index!==undefined?{index:p.index,chunkDigest:p.chunkDigest}:{}),...(p.previewDigest!==undefined?{previewDigest:p.previewDigest}:{})};
    const a=await env.SYNC_NODE_IDENTITY!.authenticateIntent(env.WORKSPACE_ID,p.actor,cred.token,cred.sequence,cred.proof,JSON.stringify(canonical));
    return a?.workspace===env.WORKSPACE_ID&&a.nodeId===p.actor;
   }
  });
 }
  if(env.REBASELINE_OWNER_APPROVAL_ENABLED==="true"&&ctx.id.name===env.WORKSPACE_ID&&
    env.JOIN_R2_RESTORE_ENABLED==="true"&&env.JOIN_PASSKEY_REQUIRED==="true"&&
   env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&env.WORKSPACE_RECOVERY_RELEASE_ENABLED==="true"&&
     env.REBASELINE_SOURCE_NODE_ID&&env.REBASELINE_VALIDATOR_NODE_ID&&rebaselinePairAllowed(env,env.REBASELINE_SOURCE_NODE_ID,env.REBASELINE_VALIDATOR_NODE_ID)&&
   env.OWNER_POLICY_STEPUP_STATE&&env.CHUNK_PROGRESS&&env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK&&
     typeof env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked==="function"&&
   typeof env.JOIN_RECIPIENT_IDENTITY?.rebaselineValidatorIdentity==="function"&&
     typeof env.JOIN_RECIPIENT_IDENTITY.recordRebaselineAssignment==="function"&&
     typeof env.JOIN_RECIPIENT_IDENTITY.clearRebaselineAssignment==="function"&&
   typeof env.WORKSPACE_RECOVERY_REWRAPPER?.rewrapRebaseline==="function"&&
     typeof env.WORKSPACE_RECOVERY_REWRAPPER.rebaselineReady==="function"){
   const w=env.WORKSPACE_ID,s=env.REBASELINE_SOURCE_NODE_ID,v=env.REBASELINE_VALIDATOR_NODE_ID,owner=
     env.OWNER_POLICY_STEPUP_STATE.getByName(w),chunk=env.CHUNK_PROGRESS.getByName(w);
   this.#validationIdentity={identity:async(workspace,node)=>workspace===w&&node===v?
       await env.JOIN_RECIPIENT_IDENTITY!.rebaselineValidatorIdentity!(w,s,v,
       graphId) as Awaited<ReturnType<ValidationAuthorityDeps["identity"]>>:null,
    live:async(workspace,node)=>workspace===w&&(node===s||node===v)&&
      await env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked!(workspace,node)===true};
   this.#validation=(async()=>{
    // Immutable deployment configuration attestation, not an authorization
    // cache. A partial/mismatched private KMS graph cannot create a grant
    // reader. Per-call durable identity/stage proof still gates live access.
    if(await env.WORKSPACE_RECOVERY_REWRAPPER!.rebaselineReady!()!==true)return null;
    const j=JSON.parse(env.PHYSICAL_DELTA_POLICY_PUBLIC_JWK!);
      if(Object.keys(j).length!==4||j.kty!=="EC"||j.crv!=="P-256"||j.d!==undefined)throw Error("rebaseline_unavailable");
    const ownerPin=await crypto.subtle.importKey("jwk",j,{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
    const jwk=JSON.parse(env.JOIN_SIGNING_JWK!);
      if(jwk.kty!=="EC"||jwk.crv!=="P-256"||!jwk.x||!jwk.y||!jwk.d)throw Error("rebaseline_unavailable");
    const signingKey=await crypto.subtle.importKey("jwk",jwk,{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
    const {kty,crv,x,y}=jwk,permitPin=await crypto.subtle.importKey("jwk",{kty,crv,x,y},{name:"ECDSA",namedCurve:"P-256"},false,["verify"]);
    const verifyCurrentApproval=async(raw:unknown)=>{
     const a=await verifyCurrentRebaselineApproval(raw,w,ownerPin,Math.floor(Date.now()/1000),async(...args)=>decodeRebaselineRPC(await owner.rebaselineCurrent(...args),65536));
     if(a.proposal.graphId!==graphId||a.proposal.sourceNode!==s||
       a.proposal.validator.nodeId!==v)throw Error("rebaseline_unavailable");
       return a;
    };
    const deps=this.#validationIdentity!;
    const authority:ReturnType<typeof createRebaselineValidationAuthority>=createRebaselineValidationAuthority({
        store:new SQLiteStore(ctx.storage),workspace:w,graphId,...deps,verifyCurrentApproval,permitPin,
     readStagedEvidence:async a=>decodeRebaselineRPC(await chunk.readStagedRebaselineEvidence(a),262144),stagedValidationFence:(...a)=>
       chunk.stagedValidationFence(...a),readStagedChunk:(...a)=>chunk.readStagedRebaselineChunk(...a),readStagedChunks:(...a)=>chunk.readStagedRebaselineChunks(...a),
     retainedActivation:async a=>decodeRebaselineRPC(await chunk.retainedRebaselineDecision(a),262144),rewrapStagedWorkspace:(a,evidence)=>
       env.WORKSPACE_RECOVERY_REWRAPPER!.rewrapRebaseline!(a,JSON.stringify(evidence)),
     authenticate:async(workspace,node,intent,credential)=>{
      if(!credential||typeof credential!=="object"||Array.isArray(credential)||Object.keys(credential).length!==4||
        workspace!==w||node!==v)return false;
      const c=credential as Record<string,unknown>;
        if(c.nodeId!==node)return false;
      const actor=await env.SYNC_NODE_IDENTITY!.authenticateIntent(workspace,node,c.token,c.sequence,c.proof,intent);
      return actor?.workspace===workspace&&actor.nodeId===node;
     },
     signPermit:(body,a,e)=>signRebaselineValidationPermit(body,a,e,signingKey,Math.floor(Date.now()/1000),b=>
       authority.preparedGrant(b,a))});
    return authority;
   })().catch(()=>null);
  }
 }
 async #validationAccess(){const authority=await this.#validation;
     if(!authority)throw Error("rebaseline_unavailable");
     return authority;}
 async rebaselineReady(){
  try{
   await this.#validationAccess();
     const e=this.env,w=e.WORKSPACE_ID,s=e.REBASELINE_SOURCE_NODE_ID!,v=e.REBASELINE_VALIDATOR_NODE_ID!,deps=this.#validationIdentity!;
   // Independent configured identity and private rewrapper readiness only.
   // Never call back into ChunkProgress readiness or fetch staged/provider data.
   const identity=await deps.identity(w,v);
   return !!identity?.live&&identity.nodeId===v&&await deps.live(w,s)===true&&await deps.live(w,v)===true;
  }catch{return false;}
 }
 async prepare(raw:unknown){
  raw=orderedRebaselineRPCApproval(raw);
  const grant=await this.#validationAccess(),r=await grant.prepare(raw),e=this.env;
  const ref=await grant.assignment(e.WORKSPACE_ID,e.REBASELINE_VALIDATOR_NODE_ID!);
  if(ref&&ref.operationId===r.operationId&&ref.proposalSHA256===r.proposalSHA256){
   if(await e.JOIN_RECIPIENT_IDENTITY!.recordRebaselineAssignment!(e.WORKSPACE_ID,e.REBASELINE_SOURCE_NODE_ID!,
     e.REBASELINE_VALIDATOR_NODE_ID!,e.JOIN_GRAPH_ID!,ref)!==true||!await grant.acknowledgeAssignment(raw,
     ref))throw Error("rebaseline_unavailable");
  }
  return r;
 }
 async activationCandidate(a:SignedRebaselineApproval){return (await this.#validationAccess()).activationCandidate(orderedRebaselineRPCApproval(a));}
 async readDetached(a:SignedRebaselineApproval,m:string,r:string){return (await this.#validationAccess()).readDetached(orderedRebaselineRPCApproval(a),m,r);}
 async revalidateChunk(a:StagedValidationAccess){return (await this.#validationAccess()).revalidate(orderedRebaselineRPCValidationAccess(a));}
 async validationStatus(a:SignedRebaselineApproval,r:SignedRebaselineActivation){
     return (await this.#validationAccess()).validationStatus(orderedRebaselineRPCApproval(a),orderedRebaselineRPCActivation(r));}
 // Existing machine-only private entrypoint, fixed operation family. No
 // source-facing permit/envelope, owner generic read or new Worker binding.
 // Token-keyed bulk range read after one open_bulk proof pass. The raw
 // request is canonical JSON {operationId,token,start,count}; no credential.
 async rebaselineValidationBulk(rawRequest:unknown){
  const grant=await this.#validationAccess().catch(()=>{throw Error("rebaseline_denied:signer_authority_unavailable");});
  return grant.readChunksBulk(rawRequest);
 }
 async rebaselineValidation(operation:string,rawIntent:unknown,credential:unknown,body?:Uint8Array){
  const grant=await this.#validationAccess().catch(()=>{throw Error("rebaseline_denied:signer_authority_unavailable");});
  const intent=decodeRebaselineRPC(rawIntent,4096),cred=decodeRebaselineRPC(credential,4096);
  if(operation!=="report"&&body!==undefined)throw Error("rebaseline_denied:signer_unexpected_body");
  switch(operation){
   case "poll":return JSON.stringify({permit:await grant.poll(intent,cred)});
   case "read_manifest":return JSON.stringify(await grant.readManifest(intent,cred));
   case "read_envelope":return grant.readEnvelope(intent,cred);
   case "read_chunk":return grant.readChunk(intent,cred);
   case "open_bulk":return JSON.stringify(await grant.openBulk(intent,cred));
   case "report":{
    if(!(body instanceof Uint8Array)||body.byteLength<1||body.byteLength>4096)throw Error("rebaseline_denied:signer_report_body");
    const accepted=await grant.report(intent,new TextDecoder("utf-8",{fatal:true}).decode(body),cred),ref=
      await grant.completedAssignment(intent,accepted),e=this.env;
    if(!ref||await e.JOIN_RECIPIENT_IDENTITY!.clearRebaselineAssignment!(e.WORKSPACE_ID,
      e.REBASELINE_SOURCE_NODE_ID!,e.REBASELINE_VALIDATOR_NODE_ID!,e.JOIN_GRAPH_ID!,ref)!==true)throw Error("rebaseline_denied:signer_assignment_clear");
    return JSON.stringify(accepted);
   }
   default:throw Error("rebaseline_denied:signer_operation");
  }
 }
 #restoreAccess(){if(!this.#restore)throw Error('join_restore_unavailable');return this.#restore;}
 restoreStatus(d:DatabaseJoinDecision,r:JoinRecipient){return this.#restoreAccess().ownerStatus(d,r);}
 approveRestore(i:JoinRestoreIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return this.#restoreAccess().approve(i,d,r,p);}
 pollRestore(actor:string,c:unknown,ticketHash?:string){return this.#restoreAccess().poll(actor,c,ticketHash);}
 authorizeRestore(p:JoinRestoreProof,c:unknown){return this.#restoreAccess().authorize(p,c);}
 revalidateRestore(a:JoinRestoreAccess){return this.#restoreAccess().revalidate(a);}
 publishRestoreEnvelope(p:JoinRestoreProof,b:Uint8Array,c:unknown){return this.#restoreAccess().publishEnvelope(p,b,c);}
 reportRestorePreview(p:JoinRestoreProof,v:JoinRestorePreview,c:unknown){return this.#restoreAccess().reportPreview(p,v,c);}
 readRestoreEnvelope(p:JoinRestoreProof,c:unknown){return this.#restoreAccess().readEnvelope(p,c);}
 readRestoreWorkspaceKey(p:JoinRestoreProof,c:unknown){return this.#restoreAccess().readWorkspaceKey(p,c);}
 sharedKeyMirror(node:string){return this.#restore?this.#restore.sharedKeyMirror(node):false;}
 // Private same-Security KMS rewrap only; source/machine entrypoints cannot
 // create/read this reservation or ask for historical source metadata.
 historicalWorkspaceRewrap(...a:Parameters<ReturnType<typeof createJoinR2RestorePolicy>["historicalWorkspaceRewrap"]>){
  if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true")return null;
  return this.#restoreAccess().historicalWorkspaceRewrap(...a);
 }
 async successorCandidate(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).successorCandidate(d,r);}
 async recoverSuccessor(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).recoverSuccessor(d,r);}
 async issueSuccessor(i:JoinSuccessorIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){
     return (await this.#authority).issueSuccessor(i,d,r,p);}
 async pollSuccessor(w:string,a:string,t:string,c:unknown){if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||
     a!==this.env.REBASELINE_VALIDATOR_NODE_ID)throw Error("join_successor_unavailable");
     return (await this.#authority).pollSuccessor(w,a,t,c);}
 async sourceTrustFor(d:DatabaseJoinDecision){return (await this.#authority).sourceTrustFor(d);}async readiness(){return (await this.#authority).readiness();}async issue(i:JoinIssueIntent,p:JoinOwnerProof){return (await this.#authority).issue(i,p);}async queueJoin(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).queueJoin(d,r);}
 async resumeStatus(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).resumeStatus(d,r);}async resume(i:JoinResumeIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return (await this.#authority).resume(i,d,r,p);}
 async challengeSource(w:string,a:string,c:unknown){return (await this.#authority).challengeSource(w,a,c);
     }async challengeRecipient(w:string,a:string,c:unknown,reference?:string){if(reference!==undefined&&
     reference!=="next"&&(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||
     a!==this.env.REBASELINE_VALIDATOR_NODE_ID))throw Error("join_successor_unavailable");
     return (await this.#authority).challengeRecipient(w,a,c,reference);
     }async offerChallenge(w:string,a:string,b:string,c:unknown){return (await this.#authority).offerChallenge(w,a,b,c);
     }async answerChallenge(w:string,a:string,b:string,c:unknown){return (await this.#authority).answerChallenge(w,a,b,
     c);
     }async verifiedPossession(d:DatabaseJoinDecision,r:JoinRecipient){
     return (await this.#authority).verifiedPossession(d,r);
     }async readyLogical(workspace:string,node:string){return (await this.#authority).readyLogical(workspace,node);
     }async revokePossession(node:string){this.#restore?.revokeNode(this.env.WORKSPACE_ID,node);
     return (await this.#authority).revokePossession(node);}
}
function registry(env:Env){verifiedGraph(env);if(!env.JOIN_REGISTRY)throw Error('join_authority_unconfigured');return env.JOIN_REGISTRY.getByName(env.WORKSPACE_ID);}
// Gate owner pairing / exact registry claim only, no challenge or grants.
export class PrivateJoinAuthority extends WorkerEntrypoint<Env>{successorCandidate(d:DatabaseJoinDecision,r:
    JoinRecipient){return registry(this.env).successorCandidate(d,r);
      }recoverSuccessor(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).recoverSuccessor(d,r);
      }issueSuccessor(i:JoinSuccessorIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){
      return registry(this.env).issueSuccessor(i,d,r,p);
      }sourceTrustFor(d:DatabaseJoinDecision){return registry(this.env).sourceTrustFor(d);
      }readiness(){return registry(this.env).readiness();
      }issue(i:JoinIssueIntent,p:JoinOwnerProof){return registry(this.env).issue(i,p);
      }queueJoin(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).queueJoin(d,r);
      }resumeStatus(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).resumeStatus(d,r);
      }resume(i:JoinResumeIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return registry(this.env).resume(i,d,r,p);
      }}
// Dedicated machine proof-v1 handler only.
export class PrivateJoinChallenge extends WorkerEntrypoint<Env>{pollSuccessor(w:string,a:string,t:string,c:
    unknown){return registry(this.env).pollSuccessor(w,a,t,c);
      }challengeSource(w:string,a:string,c:unknown){return registry(this.env).challengeSource(w,a,c);
      }challengeRecipient(w:string,a:string,c:unknown,reference?:string){return registry(this.env).challengeRecipient(w,
      a,c,reference);
      }offerChallenge(w:string,a:string,b:string,c:unknown){return registry(this.env).offerChallenge(w,a,b,c);
      }answerChallenge(w:string,a:string,b:string,c:unknown){return registry(this.env).answerChallenge(w,a,b,c);
      }}
// Private custody/artifact runner only. This is proof, not storage grant.
export class PrivateJoinPossession extends WorkerEntrypoint<Env>{verifiedPossession(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).verifiedPossession(d,r);}}
// Private revocation fanout only.
export class PrivateJoinRevoker extends WorkerEntrypoint<Env>{async revokeNode(workspace:string,node:string){if(workspace!==this.env.WORKSPACE_ID)throw Error("join_revoke_denied");await registry(this.env).revokePossession(node);return {workspace,node,revoked:true};}}


// Only the private logical cohort issuer, not the public Gate or machine
// edge, may read the exact owner-approved, possession-verified pair.
export class PrivateJoinCohortEvidence extends WorkerEntrypoint<Env>{readyLogical(workspace:string,node:string){return registry(this.env).readyLogical(workspace,node);}}

// Only Gate's authenticated owner action can request an exact restore permit.
// The owner proof is independently consumed by the original passkey service.
export class PrivateJoinR2RestoreOwner extends WorkerEntrypoint<Env>{
 status(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).restoreStatus(d,r);}
 approve(i:JoinRestoreIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return registry(this.env).approveRestore(i,d,r,p);}
}
// Only the reviewed private chunk coordinator issues content read leases.
export class PrivateJoinR2RestoreAccess extends WorkerEntrypoint<Env>{
 async authorize(p:JoinRestoreProof,c:unknown){if(p?.action!=='read-manifest'&&p?.action!=='read-chunk')throw Error('join_restore_unavailable');const a=await registry(this.env).authorizeRestore(p,c);if(!a.envelopeDigest)throw Error('join_restore_unavailable');return {intent:a.intent,envelopeDigest:a.envelopeDigest};}
 revalidate(a:JoinRestoreAccess){return registry(this.env).revalidateRestore(a);}
}
// Machine proof ingress only. Opaque hybrid ciphertext, never raw keysets.
export class PrivateJoinR2Envelope extends WorkerEntrypoint<Env>{
 rebaselineValidation(operation:string,rawIntent:unknown,credential:unknown,body?:Uint8Array){
     return registry(this.env).rebaselineValidation(operation,rawIntent,credential,body);}
 rebaselineValidationBulk(rawRequest:unknown){return registry(this.env).rebaselineValidationBulk(rawRequest);}
 poll(actor:string,c:unknown,ticketHash?:string){return registry(this.env).pollRestore(actor,c,ticketHash);}
 publish(p:JoinRestoreProof,b:Uint8Array,c:unknown){return registry(this.env).publishRestoreEnvelope(p,b,c);}
 read(p:JoinRestoreProof,c:unknown){return registry(this.env).readRestoreEnvelope(p,c);}
 readWorkspaceKey(p:JoinRestoreProof,c:unknown){return registry(this.env).readRestoreWorkspaceKey(p,c);}
 reportPreview(p:JoinRestoreProof,v:JoinRestorePreview,c:unknown){return registry(this.env).reportRestorePreview(p,v,c);}
}

// Security key-envelope registry capability: is this node an approved shared-key
// mirror (key released, not revoked)? Boolean only, no key material.
export class JoinMirrorAuthority extends WorkerEntrypoint<Env>{
  async sharedKeyMirror(workspace:string,node:string){
    return workspace===this.env.WORKSPACE_ID&&await registry(this.env).sharedKeyMirror(node)===true;
  }
}
