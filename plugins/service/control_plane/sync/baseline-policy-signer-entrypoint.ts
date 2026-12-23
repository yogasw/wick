import {WorkerEntrypoint} from "cloudflare:workers";
import {signBaselinePolicy} from "./baseline-policy-signer.ts";
import type {BaselineSignerEnv} from "./baseline-policy-signer.ts";
// Only private approved owner step-up may bind; no default fetch.
export class BaselinePolicySigner extends WorkerEntrypoint<BaselineSignerEnv>{
 sign(proposal:unknown,proof:unknown,nonce:unknown){return signBaselinePolicy(proposal,proof,nonce,this.env);}
}
