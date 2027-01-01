import {decodeRebaselineRPC,orderedRebaselineRPCProposal,orderedRebaselineRPCWitness} from "./rebaseline-rpc.ts";
import {signRebaselineApproval,signRebaselineAutoApproval,type RebaselineWitness} from "./rebaseline-approval.ts";
import {WorkerEntrypoint} from "cloudflare:workers";
import {signBaselinePolicy,signSourceJoinTrust,signPhysicalPolicy,resumePhysicalPolicy} from "./baseline-policy-signer.ts";
import type {BaselineSignerEnv} from "./baseline-policy-signer.ts";
// Only private approved owner step-up may bind; no default fetch.
export class BaselinePolicySigner extends WorkerEntrypoint<BaselineSignerEnv>{
 signRebaseline(proposal:unknown,proof:unknown,nonce:string,witness:RebaselineWitness){
   const a=this.env.BASELINE_POLICY_AUTHORIZATION;
   if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true"||!a?.rebaselineCurrent||!a.consumeRebaseline)return null;
   return signRebaselineApproval(orderedRebaselineRPCProposal(proposal),proof,nonce,orderedRebaselineRPCWitness(witness),this.env,async(...args)=>decodeRebaselineRPC(await a.rebaselineCurrent!(...args),65536),
     (...args)=>a.consumeRebaseline!(...args));
 }
 // Automatic policy path (REBASELINE_AUTO_APPROVE="true" on THIS Worker too):
 // no passkey, same scope/pin/limit/current checks, specific deny reason.
 async signRebaselineAuto(proposal:unknown,nonce:string,witness:RebaselineWitness){
   const a=this.env.BASELINE_POLICY_AUTHORIZATION;
   if(this.env.REBASELINE_OWNER_APPROVAL_ENABLED!=="true")return {denied:"rebaseline_approval_disabled"};
   if(!a?.rebaselineCurrent||!a.consumeRebaseline)return {denied:"signer_authorization_binding_missing"};
   return signRebaselineAutoApproval(orderedRebaselineRPCProposal(proposal),nonce,orderedRebaselineRPCWitness(witness),this.env,
     async(...args)=>decodeRebaselineRPC(await a.rebaselineCurrent!(...args),65536),(...args)=>a.consumeRebaseline!(...args));
 }
 sign(proposal:unknown,proof:unknown,nonce:unknown){return signBaselinePolicy(proposal,proof,nonce,this.env);}
 signPhysical(proposal:unknown,proof:unknown,nonce:unknown){return signPhysicalPolicy(proposal,proof,nonce,this.env);}
 resumePhysical(proposal:unknown,proof:unknown){return resumePhysicalPolicy(proposal,proof,this.env);}
}

// Only the private Join authority may bind this narrow public trust delegate.
export class BaselineJoinTrustSigner extends WorkerEntrypoint<BaselineSignerEnv>{sign(decision:import('../worker/src/database-join.ts').DatabaseJoinDecision,proof:unknown){return signSourceJoinTrust(decision,proof,this.env);}
 resume(decision:import("../worker/src/database-join.ts").DatabaseJoinDecision,recipient:
   import("../worker/src/database-join.ts").JoinRecipient,intent:
   import("../worker/src/database-join.ts").JoinResumeIntent,proof:unknown){return signSourceJoinTrust(decision,proof,
     this.env,{resume:{intent,recipient}});}
 successor(decision:import("../worker/src/database-join.ts").DatabaseJoinDecision,old:
   import("../worker/src/database-join.ts").DatabaseJoinDecision,recipient:
   import("../worker/src/database-join.ts").JoinRecipient,intent:
   import("../worker/src/join-successor.ts").JoinSuccessorIntent,proof:unknown){return signSourceJoinTrust(decision,
     proof,this.env,{successor:{intent,old,recipient}});
     }}
