import {WorkerEntrypoint} from "cloudflare:workers";
import {signBaselinePolicy,signSourceJoinTrust,signPhysicalPolicy,resumePhysicalPolicy} from "./baseline-policy-signer.ts";
import type {BaselineSignerEnv} from "./baseline-policy-signer.ts";
// Only private approved owner step-up may bind; no default fetch.
export class BaselinePolicySigner extends WorkerEntrypoint<BaselineSignerEnv>{
 sign(proposal:unknown,proof:unknown,nonce:unknown){return signBaselinePolicy(proposal,proof,nonce,this.env);}
 signPhysical(proposal:unknown,proof:unknown,nonce:unknown){return signPhysicalPolicy(proposal,proof,nonce,this.env);}
 resumePhysical(proposal:unknown,proof:unknown){return resumePhysicalPolicy(proposal,proof,this.env);}
}

// Only the private Join authority may bind this narrow public trust delegate.
export class BaselineJoinTrustSigner extends WorkerEntrypoint<BaselineSignerEnv>{sign(decision:import('../worker/src/database-join.ts').DatabaseJoinDecision,proof:unknown){return signSourceJoinTrust(decision,proof,this.env);}
 resume(decision:import("../worker/src/database-join.ts").DatabaseJoinDecision,recipient:import("../worker/src/database-join.ts").JoinRecipient,intent:import("../worker/src/database-join.ts").JoinResumeIntent,proof:unknown){return signSourceJoinTrust(decision,proof,this.env,{resume:{intent,recipient}});}}
