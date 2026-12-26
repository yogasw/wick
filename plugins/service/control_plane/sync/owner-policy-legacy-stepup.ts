import {canonicalPhysicalOwnerProposal,physicalProposalDigest} from "./physical-owner-contract.ts";
import {token,digest,fetchAccessKeys} from "../worker/src/auth.ts";
import type {FetchKeys} from "../worker/src/auth.ts";
import type {Store} from "../worker/src/types.ts";
import {canonicalBaselineProposal,baselineProposalDigest} from "./baseline-policy-contract.ts";
import {canonicalMappingProposal,mappingProposalDigest} from "./logical-mapping-registry.ts";
import type {SignedMappingApproval} from "./logical-mapping-registry.ts";
import {canonicalOwnerPolicyProposal,createUnlockPolicyApproval,retainUnlockPolicyApproval} from "./owner-policy-stepup.ts";
import {isWorkspaceRecoveryDeposit,createWorkspaceRecoveryDepositWitness,retainWorkspaceRecoveryDepositWitness} from "./workspace-recovery-deposit.ts";
import {canonicalRegistrationProposal,kmsPolicyKind} from "../kms/approvals.ts";
import type {StepUpEnv} from "./owner-policy-stepup.ts";
import {verifyLegacyGateOwner,legacyClientOptions,legacyAssertion} from "./legacy-gate-passkey-policy.ts";
import type {LegacyGateOwnerEnv} from "./legacy-gate-passkey-policy.ts";
interface Env extends StepUpEnv,LegacyGateOwnerEnv{
  OWNER_POLICY_PASSKEY_MODE?:string;
  JOIN_PASSKEY_REQUIRED?:string;
  LOGICAL_MAPPING_OWNER_SIGNER?:{sign(proposal:unknown,proof:unknown,nonce:string):Promise<SignedMappingApproval|null>};
  PHYSICAL_DELTA_OWNER_ENABLED?:string;
  BASELINE_POLICY_SIGNER?:{sign(proposal:unknown,proof:unknown,nonce:string):Promise<unknown>;signPhysical?(proposal:unknown,proof:unknown,nonce:string):Promise<unknown>;resumePhysical?(proposal:unknown,proof:unknown):Promise<unknown>};
  LEGACY_GATE_PASSKEY_POLICY?:{begin(intent:string,nonce:string,proof:unknown):Promise<unknown>;finish(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>;beginMapping?(intent:string,nonce:string,proof:unknown):Promise<unknown>;finishMapping?(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>;beginKMS?(intent:string,nonce:string,proof:unknown):Promise<unknown>;finishKMS?(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>};
}
type Pending={nonce:string,intent:string,jwtDigest:string,expiresAt:number,credentialId?:string};
type Approval={nonce:string,proposalDigest:string,jwtDigest:string,expiresAt:number};
const approvalKey="owner-policy:baseline-approval";
type PhysicalCandidate={proposal:ReturnType<typeof canonicalPhysicalOwnerProposal>;digest:string;expiresAt:number};
const physicalCandidateKey=(node:string)=>"owner-policy:physical-candidate:"+node;
type PhysicalResult={proposalSHA256:string;workspace:string;actor_node:string;provisioning:string};
type PhysicalSetup={workspace:string;node:string;digest:string;owner:string;nonce:string;jwtDigest:string;expiresAt:number;policyExpiresAt:number;consumed:boolean;prepared:PhysicalResult|null;installed:boolean};
const physicalKey=(pd:string)=>"owner-policy:physical:"+pd;
const physicalDeviceKey=(node:string)=>"owner-policy:physical-device:"+node;
const mappingApprovalKey="owner-policy:logical-mapping-approval";
const key="owner-policy:legacy-challenge",mappingKey="owner-policy:legacy-mapping-challenge",deny=()=>Error("owner_policy_stepup_denied");
export function createLegacyOwnerPolicyStepUp(store:Store,env:Env,{now=Date.now,fetchKeys=fetchAccessKeys}:{now?:()=>number,fetchKeys?:FetchKeys}={}){
  const mappingPasskey=(kind:unknown)=>kind==="logical-mapping"&&env.JOIN_PASSKEY_REQUIRED==="true";
  const pendingKey=(kind:unknown,deposit:boolean)=>kind==="physical"?"owner-policy:legacy-physical-challenge":deposit?"owner-policy:legacy-workspace-deposit-challenge":kmsPolicyKind(kind)?"owner-policy:legacy-kms-challenge":mappingPasskey(kind)?mappingKey:key;
  // A replacement candidate can be reviewed only after the old policy window
  // has passed and no signed result could have installed that chain.
  function permitsPhysicalCandidate(tx:Store,node:string,pd:string){
    const prior=tx.get<string>(physicalDeviceKey(node));
    if(!prior||prior===pd)return true;
    const row=tx.get<PhysicalSetup>(physicalKey(prior));
    return !!row&&row.node===node&&row.digest===prior&&row.policyExpiresAt<=now()&&!row.prepared&&!row.installed;
  }
  async function auth(kind:unknown,proposal:unknown,proof:unknown,readOnly=false){
    if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||env.OWNER_POLICY_PASSKEY_MODE!=="legacy-gate"||
       env.OWNER_PASSKEY_PIN!==undefined||!env.LEGACY_GATE_PASSKEY_POLICY||!env.WORKSPACE_ID)throw deny();
    if((mappingPasskey(kind)||kind==="physical")&&(typeof env.LEGACY_GATE_PASSKEY_POLICY.beginMapping!=="function"||typeof env.LEGACY_GATE_PASSKEY_POLICY.finishMapping!=="function"))throw deny();
    const deposit=env.WORKSPACE_RECOVERY_DEPOSIT_ENABLED==="true"&&!!env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL&&
      isWorkspaceRecoveryDeposit(kind,proposal,env.WORKSPACE_ID);
    if((kmsPolicyKind(kind)||deposit)&&(typeof env.LEGACY_GATE_PASSKEY_POLICY.beginKMS!=="function"||typeof env.LEGACY_GATE_PASSKEY_POLICY.finishKMS!=="function"))throw deny();
    // Exact KMS owner passkey is the freshness proof; the Access token must
    // still be valid for the same pinned owner, origin and session.
    const a=await verifyLegacyGateOwner(env,proof,{now,fetchKeys,readOnly:readOnly||mappingPasskey(kind)||kind==="physical"||kmsPolicyKind(kind)||deposit});
    const canonical=kind==="physical"?canonicalPhysicalOwnerProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000)):kind==="logical-mapping"?canonicalMappingProposal(proposal,env.WORKSPACE_ID):(kind==="baseline"||kind==="setup")?canonicalBaselineProposal(proposal,env.WORKSPACE_ID,Math.floor(now()/1000)):canonicalOwnerPolicyProposal(kind,proposal,env.WORKSPACE_ID);
    if(kind==="setup"){const q=canonicalBaselineProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000)).policy;if(!env.CHUNK_OWNER_POLICY||!env.KEY_ENVELOPE_OWNER_POLICY||!env.BASELINE_POLICY_SIGNER||q.allow_backup!==true||q.capture.Generation!==1||q.capture.KeyEpoch!==1||q.remote_policy_epoch!==1)throw deny();}
    if((kind==="physical"&&(env.PHYSICAL_DELTA_OWNER_ENABLED!=="true"||!env.BASELINE_POLICY_SIGNER?.signPhysical||!env.BASELINE_POLICY_SIGNER?.resumePhysical))||(kind==="logical-mapping"&&!env.LOGICAL_MAPPING_OWNER_SIGNER)||(kind==="chunk"&&!env.CHUNK_OWNER_POLICY)||(kind==="envelope"&&!deposit&&!env.KEY_ENVELOPE_OWNER_POLICY)||(kind==="baseline"&&!env.BASELINE_POLICY_SIGNER)||(kind==="kms-unlock"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!env.KMS_UNLOCK_POLICY))||(kind==="kms-manual"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||!env.KMS_MANUAL_DECISION))||(kind==="kms-register"&&(env.KMS_UNLOCK_POLICY_ENABLED!=="true"||env.KMS_REGISTRATION_ENABLED!=="true"||!env.KMS_REGISTRATION)))throw deny();
    if(kind==="physical"){
      const p=canonicalPhysicalOwnerProposal(canonical,env.WORKSPACE_ID,Math.floor(now()/1000)),pd=await physicalProposalDigest(p);
      const candidate=store.get<PhysicalCandidate>(physicalCandidateKey(p.policy.source.node_id));
      const existing=store.get<PhysicalSetup>(physicalKey(pd));
      if(!existing&&(!candidate||candidate.digest!==pd||candidate.expiresAt<=now()||JSON.stringify(candidate.proposal)!==JSON.stringify(p)))throw deny();
    }
    const intent=await digest(JSON.stringify(["wick:legacy-owner-policy-stepup:v1",env.WORKSPACE_ID,a.actor,a.email,a.proof.origin,kind,canonical]));
    return {...a,canonical,intent,kind,deposit};
  }
  type Signed={trust:string;policy:string;owner_public_der:string};
  type Setup={intent:string;actor:string;email:string;workspace:string;node:string;envelopeSHA256:string;expiresAt:number;policyExpiresAt:number;envelopeApproved:boolean;scopeApproved:boolean;signed:Signed|null;blocked:boolean;signingNonce?:string};
  const setupKey=(node:string)=>"owner-policy:initial-setup:"+node;
  let setupBusy=false;
  const setupView=(s:Setup)=>({
    envelopeApproved:s.envelopeApproved,scopeApproved:s.scopeApproved,signed:s.signed,blocked:s.blocked,
    approval:s.expiresAt>now()?"active":"expired"
  });
  const emptyView=()=>({envelopeApproved:false,scopeApproved:false,signed:null,blocked:false,approval:"none"});
  const signedResult=(v:unknown):v is Signed=>!!v&&typeof v==="object"&&Object.keys(v).length===3&&["trust","policy","owner_public_der"].every(k=>Object.hasOwn(v,k)&&typeof (v as Record<string,unknown>)[k]==="string"&&(v as Record<string,string>)[k].length<=65536);
  type Auth=Awaited<ReturnType<typeof auth>>;
  function rowKey(a:Auth){const p=canonicalBaselineProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000)).policy;return setupKey(p.node_id);}
  function setupFor(a:Auth){const s=store.get<Setup>(rowKey(a));if(!s||s.intent!==a.intent||s.actor!==a.actor||s.email!==a.email)throw deny();return s;}
  function updateSetup(a:Auth,patch:Partial<Setup>){return store.atomic(tx=>{const k=rowKey(a),s=tx.get<Setup>(k);if(!s||s.intent!==a.intent||s.actor!==a.actor||s.email!==a.email)throw deny();const next={...s,...patch};tx.put(k,next);return next;});}
  async function advance(a:Auth,attempts=1){
    if(setupBusy)return setupView(setupFor(a));
    setupBusy=true;
    try{
      let s=setupFor(a);const k=rowKey(a);
      if(s.blocked||s.signed||s.expiresAt<=now())return setupView(s);
      // A crash after consumption but before signed result persistence is ambiguous.
      if(s.signingNonce){
        s=store.atomic(tx=>{const current=tx.get<Setup>(k)!;const old=tx.get<Approval>(approvalKey);if(old?.nonce===current.signingNonce){tx.remove(approvalKey);delete current.signingNonce;}else current.blocked=true;tx.put(k,current);return current;});
        if(s.blocked)return setupView(s);
      }
      const canonical=canonicalBaselineProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000));const p=canonical.policy,c=p.capture;
      const policy={workspace:p.workspace,sender:p.node_id,receiver:p.node_id,dataset:"all",keyId:c.Scope.KeyID,keyEpoch:c.KeyEpoch};
      const scope={purpose:"snapshot",...policy,recoveryFingerprint:p.recovery_fingerprint,envelopeSHA256:p.envelope_sha256};
      const ep={scope,enabled:true,expectedRevision:0},cp={policy,enabled:true,expectedEpoch:0};
      if(!s.envelopeApproved){
        const manager=env.KEY_ENVELOPE_OWNER_POLICY!;
        let r=await manager.initialApproved?.(ep,a.proof);
        if(!r)r=await manager.mutate(ep,a.proof);
        if(!r)r=await manager.initialApproved?.(ep,a.proof);
        // A missing response is not proof of a conflicting CAS. Retrying CAS-0
        // or exact CAS-1 readback cannot overwrite a changed/revoked rule.
        if(!r)return setupView(s);
        if(typeof r!=="object"||Object.keys(r).length!==1||(r as {revision?:unknown}).revision!==1)return setupView(updateSetup(a,{blocked:true}));
        s=updateSetup(a,{envelopeApproved:true});
      }
      if(!s.scopeApproved){
        await auth("setup",canonical,a.proof);if(s.expiresAt<=now())return setupView(s);
        const manager=env.CHUNK_OWNER_POLICY!;
        let r=await manager.initialApproved?.(cp,a.proof);
        if(!r)r=await manager.mutate(cp,a.proof);
        if(!r)r=await manager.initialApproved?.(cp,a.proof);
        if(!r)return setupView(s);
        if(typeof r!=="object"||Object.keys(r).length!==1||(r as {epoch?:unknown}).epoch!==1)return setupView(updateSetup(a,{blocked:true}));
        s=updateSetup(a,{scopeApproved:true});
      }
      for(let i=0;i<attempts;i++){
        await auth("setup",canonical,a.proof);if(s.expiresAt<=now())break;
        const approval:Approval={nonce:token(),proposalDigest:await baselineProposalDigest(canonical),jwtDigest:await digest(a.proof.jwt),expiresAt:Math.min(s.expiresAt,now()+15000)};
        const accepted=store.atomic(tx=>{const prior=tx.get<Approval>(approvalKey);if(prior&&prior.expiresAt>now())return false;const row=tx.get<Setup>(k);if(!row||row.intent!==a.intent||row.signingNonce||row.signed||row.blocked)return false;tx.put(approvalKey,approval);tx.put(k,{...row,signingNonce:approval.nonce});return true;});
        if(!accepted)break;
        let result:unknown=null;try{result=await env.BASELINE_POLICY_SIGNER!.sign(canonical,a.proof,approval.nonce);}catch{}
        s=store.atomic(tx=>{const row=tx.get<Setup>(k);if(!row||row.signingNonce!==approval.nonce)throw deny();const current=tx.get<Approval>(approvalKey);if(current?.nonce===approval.nonce){tx.remove(approvalKey);if(result!==null&&result!==undefined)row.blocked=true;}else if(signedResult(result))row.signed=result;else row.blocked=true;delete row.signingNonce;tx.put(k,row);return row;});
        if(s.signed||s.blocked)return setupView(s);
        if(i+1<attempts)await new Promise(resolve=>setTimeout(resolve,2500));
      }
      return setupView(setupFor(a));
    }catch{return setupView(setupFor(a));}finally{setupBusy=false;}
  }
  async function status(kind:unknown,proposal:unknown,proof:unknown){try{if(kind==="physical")return await physicalStatus(proposal,proof);if(kind!=="setup")throw deny();const a=await auth(kind,proposal,proof,true);if(!store.get<Setup>(rowKey(a)))return emptyView();return setupView(setupFor(a));}catch{return null;}}
  async function resume(kind:unknown,proposal:unknown,proof:unknown){try{if(kind==="physical")return await resumePhysical(proposal,proof);if(kind!=="setup")throw deny();return await advance(await auth(kind,proposal,proof),4);}catch{return null;}}
  function readSignedSetup(workspace:unknown,node:unknown,hash:unknown){if(typeof node!=="string"||!node)return null;const s=store.get<Setup>(setupKey(node));if(!s||s.workspace!==workspace||s.node!==node||s.envelopeSHA256!==hash||s.blocked||!s.signed||s.policyExpiresAt<=now())return null;return {envelopeSHA256:s.envelopeSHA256,workspace:s.workspace,actor_node:s.node,...s.signed};}
  async function begin(kind:unknown,proposal:unknown,proof:unknown){
    try{
      const a=await auth(kind,proposal,proof);
      if(kind==="physical"){
        const p=canonicalPhysicalOwnerProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000)),pd=await physicalProposalDigest(p);
        if(!permitsPhysicalCandidate(store,p.policy.source.node_id,pd))throw deny();
        const row=store.get<PhysicalSetup>(physicalKey(pd));
        if(row?.installed||row?.prepared||row&&row.expiresAt>now())throw deny();
      }
      if(kind==="setup"){
        const prior=store.get<Setup>(rowKey(a));
        if(prior&&(prior.intent!==a.intent||prior.actor!==a.actor||prior.email!==a.email||
          prior.signed||prior.blocked||prior.expiresAt>now()))throw deny();
      }
      if(setupBusy)throw deny();
      const r:Pending={nonce:token(),intent:a.intent,jwtDigest:a.jwtDigest,expiresAt:now()+45000};
      const k=pendingKey(kind,a.deposit);store.atomic(tx=>tx.put(k,r));
      const raw=await (kmsPolicyKind(kind)||a.deposit?env.LEGACY_GATE_PASSKEY_POLICY!.beginKMS!(r.intent,r.nonce,a.proof):(mappingPasskey(kind)||kind==="physical")?env.LEGACY_GATE_PASSKEY_POLICY!.beginMapping!(r.intent,r.nonce,a.proof):env.LEGACY_GATE_PASSKEY_POLICY!.begin(r.intent,r.nonce,a.proof));
      const options=legacyClientOptions(raw,a.rpId);
      store.atomic(tx=>{
        const current=tx.get<Pending>(k);
        if(!current||current.nonce!==r.nonce||current.expiresAt<=now())throw deny();
        tx.put(k,{...r,credentialId:options.allowCredentials[0].id});
      });
      return options;
    }catch{return null;}
  }
  async function finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown){
    try{
      if(setupBusy)throw deny();
      const a=await auth(kind,proposal,proof),converted=legacyAssertion(assertion);
      const challengeKey=pendingKey(kind,a.deposit),r=store.get<Pending>(challengeKey);
      if(!r||r.intent!==a.intent||r.jwtDigest!==a.jwtDigest||r.expiresAt<=now()||r.credentialId!==converted.id)throw deny();
      // The original legacy DO owns all credential and authenticator counter
      // verification and atomically consumes its original pending ceremony.
      if(await (kmsPolicyKind(kind)||a.deposit?env.LEGACY_GATE_PASSKEY_POLICY!.finishKMS!(r.intent,r.nonce,a.proof,assertion):(mappingPasskey(kind)||kind==="physical")?env.LEGACY_GATE_PASSKEY_POLICY!.finishMapping!(r.intent,r.nonce,a.proof,assertion):env.LEGACY_GATE_PASSKEY_POLICY!.finish(r.intent,r.nonce,a.proof,assertion))!==true)throw deny();
      const checked=await auth(kind,proposal,proof);
      if(checked.intent!==r.intent||checked.jwtDigest!==r.jwtDigest)throw deny();
      if(kind==="setup"){
        const canonical=canonicalBaselineProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000));const p=canonical.policy,k=setupKey(p.node_id);
        store.atomic(tx=>{
          const current=tx.get<Pending>(key),prior=tx.get<Setup>(k);
          if(!current||current.nonce!==r.nonce||current.intent!==r.intent||current.expiresAt<=now())throw deny();
          const expiresAt=Math.min(now()+8*60000,p.expires_at*1000);
          // Renew only the identical, unfinished proposal with a fresh owner
          // passkey. Never erase approvals, change scope, or repeat a signature.
          if(prior&&(prior.intent!==a.intent||prior.actor!==a.actor||prior.email!==a.email||
            prior.signed||prior.blocked||prior.expiresAt>now()))throw deny();
          tx.remove(key);
          tx.put(k,prior?{...prior,expiresAt}:{intent:a.intent,actor:a.actor,email:a.email,
            workspace:p.workspace,node:p.node_id,envelopeSHA256:p.envelope_sha256,expiresAt,
            policyExpiresAt:p.expires_at*1000,envelopeApproved:false,scopeApproved:false,signed:null,blocked:false} satisfies Setup);
        });
        return advance(a,4);
      }
      if(kind==="physical"){
        const p=canonicalPhysicalOwnerProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000)),pd=await physicalProposalDigest(p),node=p.policy.source.node_id;
        const nonce=token(),jwtDigest=await digest(a.proof.jwt);
        store.atomic(tx=>{
          const current=tx.get<Pending>(challengeKey),prior=tx.get<PhysicalSetup>(physicalKey(pd)),candidate=tx.get<PhysicalCandidate>(physicalCandidateKey(node));
          if(!current||current.nonce!==r.nonce||current.intent!==r.intent||current.expiresAt<=now()||
           !candidate||candidate.digest!==pd||candidate.expiresAt<=now()||!permitsPhysicalCandidate(tx,node,pd)||
           prior&&(prior.prepared||prior.installed||prior.expiresAt>now()))throw deny();
          tx.remove(challengeKey);tx.put(physicalDeviceKey(node),pd);
          tx.put(physicalKey(pd),{workspace:env.WORKSPACE_ID!,node,digest:pd,owner:a.actor,nonce,jwtDigest,expiresAt:Math.min(r.expiresAt,now()+30000),policyExpiresAt:p.policy.remote.expiresAt*1000,consumed:false,prepared:null,installed:false} satisfies PhysicalSetup);
        });
        return await env.BASELINE_POLICY_SIGNER!.signPhysical!(p,a.proof,nonce);
      }
      const approval:Approval|null=kind==="baseline"?{nonce:token(),proposalDigest:await baselineProposalDigest(a.canonical),jwtDigest:await digest(a.proof.jwt),expiresAt:Math.min(r.expiresAt,now()+30000)}:kind==="logical-mapping"?{nonce:token(),proposalDigest:await mappingProposalDigest(canonicalMappingProposal(a.canonical,env.WORKSPACE_ID!)),jwtDigest:await digest(a.proof.jwt),expiresAt:Math.min(r.expiresAt,now()+30000)}:null;
      const depositWitness=a.deposit?await createWorkspaceRecoveryDepositWitness(a.canonical,env.WORKSPACE_ID!,a.actor,r.expiresAt,now()):null;
      const unlockApproval=kmsPolicyKind(kind)?await createUnlockPolicyApproval(a.canonical,env.WORKSPACE_ID!,a.actor,r.expiresAt,now(),kind):null;
      const exactApprovalKey=kind==="logical-mapping"?mappingApprovalKey:approvalKey;
      store.atomic(tx=>{
        const current=tx.get<Pending>(challengeKey);
        if(!current||current.nonce!==r.nonce||current.intent!==r.intent||current.expiresAt<=now())throw deny();
        tx.remove(challengeKey);if(unlockApproval)retainUnlockPolicyApproval(tx,unlockApproval,now());if(depositWitness)retainWorkspaceRecoveryDepositWitness(tx,depositWitness,now());if(approval){const prior=tx.get<Approval>(exactApprovalKey);if(approval.expiresAt<=now()||prior&&prior.expiresAt>now())throw deny();tx.put(exactApprovalKey,approval);}
      });
      if(approval&&kind==="logical-mapping"){const result=await env.LOGICAL_MAPPING_OWNER_SIGNER!.sign(a.canonical,a.proof,approval.nonce);if(!result)return null;return result;}
      if(approval){const result=await env.BASELINE_POLICY_SIGNER!.sign(a.canonical,a.proof,approval.nonce);if(!result||typeof result!=="object"||Object.keys(result).length!==3||!["trust","policy","owner_public_der"].every(k=>Object.hasOwn(result,k)&&typeof (result as Record<string,unknown>)[k]==="string"&&((result as Record<string,string>)[k]).length<=65536))return null;return result;}
      const result=await (depositWitness?env.WORKSPACE_RECOVERY_DEPOSIT_APPROVAL!.mutate(a.canonical,a.actor,depositWitness.nonce):kind==="chunk"?env.CHUNK_OWNER_POLICY!.mutate(a.canonical,a.proof):kind==="kms-unlock"?env.KMS_UNLOCK_POLICY!.mutate(a.canonical,a.actor,unlockApproval!.nonce):kind==="kms-manual"?env.KMS_MANUAL_DECISION!.mutate(a.canonical,a.actor,unlockApproval!.nonce):kind==="kms-register"?env.KMS_REGISTRATION!.mutate(a.canonical,a.actor,unlockApproval!.nonce):env.KEY_ENVELOPE_OWNER_POLICY!.mutate(a.canonical,a.proof));
      if(kind==="kms-register"){
        const expected=canonicalRegistrationProposal(a.canonical,env.WORKSPACE_ID!).expectedGeneration+1;
        return result&&typeof result==="object"&&Object.keys(result).length===1&&(result as Record<string,unknown>).generation===expected?{generation:expected}:null;
      }
      if(kind==="kms-manual")return result&&typeof result==="object"&&Object.keys(result).length===1&&typeof (result as Record<string,unknown>).approved==="boolean"?result:null;
      const field=kind==="chunk"?"epoch":"revision";
      const expected=kind==="chunk"?(a.canonical as {expectedEpoch:number}).expectedEpoch:(a.canonical as {expectedRevision:number}).expectedRevision;
      if(!result||typeof result!=="object"||Object.keys(result).length!==1||(result as Record<string,unknown>)[field]!==expected+1)return null;
      return {[field]:expected+1};
    }catch{return null;}
  }
  async function physicalStatus(proposal:unknown,proof:unknown){
    const a=await auth("physical",proposal,proof,true),p=canonicalPhysicalOwnerProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000)),pd=await physicalProposalDigest(p);
    const row=store.get<PhysicalSetup>(physicalKey(pd));
    if(!permitsPhysicalCandidate(store,p.policy.source.node_id,pd))return {status:"scope-conflict"};
    if(!row)return {status:"awaiting-owner"};
    return {status:row.installed?"approved":row.prepared?"prepared":row.expiresAt>now()?"pending":"awaiting-owner"};
  }
  async function resumePhysical(proposal:unknown,proof:unknown){
    const a=await auth("physical",proposal,proof),p=canonicalPhysicalOwnerProposal(a.canonical,env.WORKSPACE_ID!,Math.floor(now()/1000)),pd=await physicalProposalDigest(p);
    const row=store.get<PhysicalSetup>(physicalKey(pd));
    if(!row||row.owner!==a.actor||row.policyExpiresAt<=now())throw deny();
    if(row.installed&&row.prepared)return row.prepared;
    if(!row.prepared)return null;
    return env.BASELINE_POLICY_SIGNER!.resumePhysical!(p,a.proof);
  }
  function consumePhysicalApproval(nonce:unknown,pd:unknown,jd:unknown){try{return store.atomic(tx=>{
    if(typeof pd!=="string"||! /^[a-f0-9]{64}$/.test(pd))return false;
    const row=tx.get<PhysicalSetup>(physicalKey(pd));
    if(!row||row.expiresAt<=now()||row.policyExpiresAt<=now()||row.nonce!==nonce||row.jwtDigest!==jd||row.consumed||row.prepared||row.installed)return false;
    tx.put(physicalKey(pd),{...row,consumed:true});return true;
  });}catch{return false;}}
  function retainPhysicalResult(nonce:unknown,result:unknown){try{
    if(!result||typeof result!=="object"||Object.keys(result).length!==4)return false;
    const r=result as PhysicalResult;
    if(typeof r.proposalSHA256!=="string"||! /^[a-f0-9]{64}$/.test(r.proposalSHA256)||typeof r.provisioning!=="string"||r.provisioning.length>65536)return false;
    return store.atomic(tx=>{
      const row=tx.get<PhysicalSetup>(physicalKey(r.proposalSHA256));
      if(!row||!row.consumed||row.nonce!==nonce||row.workspace!==r.workspace||row.node!==r.actor_node||row.policyExpiresAt<=now()||tx.get(physicalDeviceKey(row.node))!==row.digest||row.prepared&&JSON.stringify(row.prepared)!==JSON.stringify(r))return false;
      if(!row.prepared)tx.put(physicalKey(row.digest),{...row,prepared:r});return true;
    });
  }catch{return false;}}
  function readPhysicalPrepared(pd:unknown){if(typeof pd!=="string"||! /^[a-f0-9]{64}$/.test(pd))return null;const row=store.get<PhysicalSetup>(physicalKey(pd));return row&&row.policyExpiresAt>now()&&row.prepared?row.prepared:null;}
  function completePhysical(pd:unknown,result:unknown){try{return store.atomic(tx=>{
    if(typeof pd!=="string"||! /^[a-f0-9]{64}$/.test(pd))return false;
    const row=tx.get<PhysicalSetup>(physicalKey(pd));
    if(!row||!row.prepared||row.policyExpiresAt<=now()||JSON.stringify(row.prepared)!==JSON.stringify(result)||tx.get(physicalDeviceKey(row.node))!==pd)return false;
    if(!row.installed)tx.put(physicalKey(pd),{...row,installed:true});return true;
  });}catch{return false;}}
  async function proposePhysical(workspace:unknown,node:unknown,pd:unknown,raw:unknown){
    if(env.PHYSICAL_DELTA_OWNER_ENABLED!=="true"||workspace!==env.WORKSPACE_ID||typeof node!=="string"||!env.WORKSPACE_ID)return null;
    try{
      const proposal=canonicalPhysicalOwnerProposal(raw,env.WORKSPACE_ID,Math.floor(now()/1000)),digest=await physicalProposalDigest(proposal);
      if(pd!==digest||proposal.policy.source.node_id!==node)return null;
      return store.atomic(tx=>{
        if(!permitsPhysicalCandidate(tx,node,digest))return null;
        const old=tx.get<PhysicalCandidate>(physicalCandidateKey(node));
        if(old&&old.digest!==digest){
          const oldRemote=old.proposal.policy.remote,remote=proposal.policy.remote;
          if(oldRemote.expiresAt*1000>now()||remote.issuedAt<oldRemote.expiresAt)return null;
          const sameScope={...proposal,policy:{...proposal.policy,remote:{...remote,issuedAt:oldRemote.issuedAt,expiresAt:oldRemote.expiresAt}}};
          if(JSON.stringify(sameScope)!==JSON.stringify(old.proposal))return null;
        }else if(!old&&tx.get(physicalDeviceKey(node)))return null;
        tx.put(physicalCandidateKey(node),{proposal,digest,expiresAt:Math.min(now()+15*60_000,proposal.policy.remote.expiresAt*1000)} satisfies PhysicalCandidate);
        const row=tx.get<PhysicalSetup>(physicalKey(digest));
        return {status:row?.installed?"approved":row?.prepared?"prepared":"awaiting-owner",proposalSHA256:digest};
      });
    }catch{return null;}
  }
  async function physicalCandidate(node:unknown,proof:unknown){
    if(env.PHYSICAL_DELTA_OWNER_ENABLED!=="true"||typeof node!=="string"||!env.WORKSPACE_ID)return null;
    try{
      await verifyLegacyGateOwner(env,proof,{now,fetchKeys,readOnly:true});
      const candidate=store.get<PhysicalCandidate>(physicalCandidateKey(node));
      if(!candidate)return {proposal:null,status:"not-configured"};
      const row=store.get<PhysicalSetup>(physicalKey(candidate.digest));
      if(candidate.proposal.policy.remote.expiresAt*1000<=now()||candidate.expiresAt<=now()&&!row?.prepared)return {proposal:null,status:"not-configured"};
      const status=await physicalStatus(candidate.proposal,proof);
      return {proposal:candidate.proposal,status:status.status};
    }catch{return null;}
  }
  function readSignedPhysical(workspace:unknown,node:unknown,pd:unknown){
    if(typeof pd!=="string"||! /^[a-f0-9]{64}$/.test(pd)||typeof node!=="string")return null;
    const row=store.get<PhysicalSetup>(physicalKey(pd));
    return row&&row.workspace===workspace&&row.node===node&&row.installed&&row.prepared&&row.policyExpiresAt>now()&&store.get(physicalDeviceKey(node))===pd?row.prepared:null;
  }
  function consumeBaselineApproval(nonce:unknown,pd:unknown,jd:unknown){try{return store.atomic(tx=>{const a=tx.get<Approval>(approvalKey);if(!a||a.expiresAt<=now()||a.nonce!==nonce||a.proposalDigest!==pd||a.jwtDigest!==jd)return false;tx.remove(approvalKey);return true;});}catch{return false;}}
  function consumeMappingApproval(nonce:unknown,pd:unknown,jd:unknown){try{return store.atomic(tx=>{const a=tx.get<Approval>(mappingApprovalKey);if(!a||a.expiresAt<=now()||a.nonce!==nonce||a.proposalDigest!==pd||a.jwtDigest!==jd)return false;tx.remove(mappingApprovalKey);return true;});}catch{return false;}}
  // Internal signer evidence only. Do not expose as Gate/machine owner
  // status: the signed package must be verified under an independent pin.
  function readRebaselineOwnerPackages(workspace:string,node:string){
    if(env.PHYSICAL_DELTA_OWNER_ENABLED!=="true"||workspace!==env.WORKSPACE_ID||! /^[A-Za-z0-9_-]{1,64}$/.test(node))return null;
    return store.atomic(tx=>{
      const setup=tx.get<Setup>(setupKey(node)),pd=tx.get<string>(physicalDeviceKey(node));
      if(!setup||setup.workspace!==workspace||setup.node!==node||setup.blocked||!setup.envelopeApproved||
        !setup.scopeApproved||!signedResult(setup.signed)||!pd||! /^[a-f0-9]{64}$/.test(pd))return null;
      const physical=tx.get<PhysicalSetup>(physicalKey(pd));
      if(!physical||physical.workspace!==workspace||physical.node!==node||physical.digest!==pd||
        !physical.installed||!physical.consumed||physical.policyExpiresAt<=now()||!physical.prepared||
        physical.prepared.proposalSHA256!==pd||physical.prepared.workspace!==workspace||physical.prepared.actor_node!==node)return null;
      return {baseline:setup.signed,physical:physical.prepared};
    });
  }
  return {readRebaselineOwnerPackages,begin,finish,consumeBaselineApproval,consumeMappingApproval,status,resume,
      readSignedSetup,consumePhysicalApproval,retainPhysicalResult,readPhysicalPrepared,completePhysical,
      readSignedPhysical,proposePhysical,physicalCandidate};
}
export type LegacyOwnerStepUpEnv=Env;
