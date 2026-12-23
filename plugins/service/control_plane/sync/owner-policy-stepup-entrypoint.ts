import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {SQLiteStore} from "../worker/src/store.ts";
import {createOwnerPolicyStepUp} from "./owner-policy-stepup.ts";
import {createLegacyOwnerPolicyStepUp} from "./owner-policy-legacy-stepup.ts";
import type {LegacyOwnerStepUpEnv} from "./owner-policy-legacy-stepup.ts";
interface Env extends LegacyOwnerStepUpEnv { OWNER_POLICY_STEPUP_STATE?:DurableObjectNamespace<OwnerPolicyStepUpState> }
export class OwnerPolicyStepUpState extends DurableObject<Env>{
  private stepup:ReturnType<typeof createOwnerPolicyStepUp>|ReturnType<typeof createLegacyOwnerPolicyStepUp>;
  constructor(ctx:DurableObjectState,env:Env){super(ctx,env);this.stepup=env.OWNER_POLICY_PASSKEY_MODE==="legacy-gate"?createLegacyOwnerPolicyStepUp(new SQLiteStore(ctx.storage),env):createOwnerPolicyStepUp(new SQLiteStore(ctx.storage),env);}
  begin(kind:unknown,proposal:unknown,proof:unknown){return this.stepup.begin(kind,proposal,proof);}
  finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown){return this.stepup.finish(kind,proposal,proof,assertion);}
  consumeBaselineApproval(nonce:unknown,pd:unknown,jd:unknown){return "consumeBaselineApproval" in this.stepup?this.stepup.consumeBaselineApproval(nonce,pd,jd):false;}
}
function state(env:Env){
  if(env.OWNER_POLICY_STEPUP_ENABLED!=="true"||!env.WORKSPACE_ID||!env.OWNER_POLICY_STEPUP_STATE)throw Error("owner_policy_stepup_unavailable");
  return env.OWNER_POLICY_STEPUP_STATE.getByName(env.WORKSPACE_ID);
}
// Only reviewed Gate owner ingress gets this private binding. No default fetch.
export class OwnerPolicyStepUp extends WorkerEntrypoint<Env>{
  begin(...args:Parameters<OwnerPolicyStepUpState["begin"]>){return state(this.env).begin(...args);}
  finish(...args:Parameters<OwnerPolicyStepUpState["finish"]>){return state(this.env).finish(...args);}
}

// Bind only to the dedicated native policy signer; never Gate or browser.
export class BaselinePolicyAuthorization extends WorkerEntrypoint<Env>{consume(nonce:unknown,pd:unknown,jd:unknown){return state(this.env).consumeBaselineApproval(nonce,pd,jd);}}
