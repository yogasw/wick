import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createLogicalPolicy} from './logical-policy.ts';
import type {LogicalPolicyDeps,LogicalJoinGrant} from './logical-policy.ts';
import type {LogicalPublication,Recipient} from './logical-sync.ts';
interface Env {WORKSPACE_ID:string;
    REBASELINE_OWNER_APPROVAL_ENABLED?:string;
    REBASELINE_SOURCE_NODE_ID?:string;
    REBASELINE_VALIDATOR_NODE_ID?:string;
    LOGICAL_SYNC_MODE?:string;
    LOGICAL_SYNC_GRAPH_ID?:string;
    LOGICAL_POLICY_REGISTRY?:DurableObjectNamespace<LogicalPolicyRegistry>;
    JOIN_POSSESSION?:{verifiedPossession:LogicalPolicyDeps['verifiedPossession']};
    JOIN_BASELINE_EVIDENCE?:{evidence:LogicalPolicyDeps['sourceEvidence']};
    LOGICAL_MAPPING_AUTHORITY?:{authorizeMappings:LogicalPolicyDeps['authorizeMappings']};
    SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked:LogicalPolicyDeps['live']}}
function graph(e:Env){const g=e.LOGICAL_SYNC_GRAPH_ID;if(e.LOGICAL_SYNC_MODE!=='reviewed'||!e.WORKSPACE_ID||typeof g!=='string'||!/^[a-f0-9]{64}$/u.test(g)||!e.JOIN_POSSESSION||!e.JOIN_BASELINE_EVIDENCE||!e.LOGICAL_MAPPING_AUTHORITY||!e.SYNC_NODE_IDENTITY)throw Error('logical_policy_unconfigured');return g;}
export class LogicalPolicyRegistry extends DurableObject<Env>{
 #policy:ReturnType<typeof createLogicalPolicy>;
 constructor(ctx:DurableObjectState,env:Env){super(ctx,env);
     this.#policy=createLogicalPolicy({store:new SQLiteStore(ctx.storage),workspace:env.WORKSPACE_ID,graphId:graph(env),
       verifiedPossession:(...a)=>env.JOIN_POSSESSION!.verifiedPossession(...a),sourceEvidence:(...a)=>
       env.JOIN_BASELINE_EVIDENCE!.evidence(...a),authorizeMappings:g=>env.LOGICAL_MAPPING_AUTHORITY!.authorizeMappings(g),
 successorScope:g=>env.REBASELINE_OWNER_APPROVAL_ENABLED==='true'&&
   g.decision.sourceNode===env.REBASELINE_SOURCE_NODE_ID&&
   g.recipient.nodeId===env.REBASELINE_VALIDATOR_NODE_ID,
 live:(...a)=>env.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(...a)});}
 grantJoin(g:LogicalJoinGrant){return this.#policy.grantJoin(g);}authorize(p:LogicalPublication,r:Recipient,o:'publish'|'read'){return this.#policy.authorize(p,r,o);}revokeNode(workspace:string,node:string){return this.#policy.revokeNode(workspace,node);}
}
function registry(env:Env){graph(env);if(!env.LOGICAL_POLICY_REGISTRY)throw Error('logical_policy_unconfigured');return env.LOGICAL_POLICY_REGISTRY.getByName(env.WORKSPACE_ID);}
// Private reviewed artifact/mapping authority only. No device or Gate owner UI.
export class LogicalPolicyManager extends WorkerEntrypoint<Env>{grantJoin(g:LogicalJoinGrant){return registry(this.env).grantJoin(g);}}
// Logical delivery worker only; cannot create or mutate a grant.
export class LogicalPolicyVerifier extends WorkerEntrypoint<Env>{authorize(p:LogicalPublication,r:Recipient,o:'publish'|'read'){return registry(this.env).authorize(p,r,o);}}
// Private logical revocation coordinator only.
export class LogicalPolicyRevoker extends WorkerEntrypoint<Env>{revokeNode(workspace:string,node:string){return registry(this.env).revokeNode(workspace,node);}}
