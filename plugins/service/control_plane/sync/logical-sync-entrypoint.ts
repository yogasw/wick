// Durable private named RPC graph. Gate may hold the machine-call capability
// only after explicit opt-in; owner policy/revocation, storage lease, and signer
// are separate private services. No default/public handler.
import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createLogicalSync} from './logical-sync.ts';
import type {MappingAttestation} from './logical-mapping-registry.ts';
import type {SignedApplyPermit} from './logical-apply-permit.ts';
import type {Blob,LogicalPublication,Recipient,StorageProof} from './logical-sync.ts';
interface Env {
 WORKSPACE_ID:string; LOGICAL_SYNC_GRAPH_ID?:string; LOGICAL_SYNC_MODE?:string;
 LOGICAL_SYNC?:DurableObjectNamespace<LogicalSyncRegistry>;
 SYNC_NODE_IDENTITY?:{authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>};
 LOGICAL_POLICY?:{authorize(publication:LogicalPublication,recipient:Recipient,operation:'publish'|'read'):Promise<boolean>};
 LOGICAL_STORAGE?:{put(blob:Blob,lease:string,body:Uint8Array):Promise<StorageProof>;read(blob:Blob,lease:string):Promise<Uint8Array>};
 LOGICAL_POLICY_REVOKER?:{revokeNode(workspace:string,node:string):Promise<{workspace:string,node:string,revoked:boolean}>};
 LOGICAL_REMOTE_APPLY_MODE?:string;
 LOGICAL_MAPPING_REVOKER?:{revokeNode(workspace:string,node:string):Promise<{workspace:string,node:string,revoked:boolean}>};
 LOGICAL_REMOTE_APPLY_ISSUER?:{issue(workspace:string,node:string,cursor:number,attestation?:MappingAttestation):Promise<SignedApplyPermit>};
 LOGICAL_SIGNER?:{sign(body:string):Promise<string>;verify(body:string,signature:string):Promise<boolean>};
}
function graph(env:Env){const g=env.LOGICAL_SYNC_GRAPH_ID;if(env.LOGICAL_SYNC_MODE!=='reviewed' || typeof g!=='string'||!/^[a-f0-9]{64}$/u.test(g)||!env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||!env.LOGICAL_POLICY||!env.LOGICAL_POLICY_REVOKER||!env.LOGICAL_STORAGE||!env.LOGICAL_SIGNER||(env.LOGICAL_REMOTE_APPLY_MODE==='reviewed'&&(!env.LOGICAL_REMOTE_APPLY_ISSUER||!env.LOGICAL_MAPPING_REVOKER)))throw Error('logical_sync_unconfigured');return g;}
export class LogicalSyncRegistry extends DurableObject<Env>{
 #sync:ReturnType<typeof createLogicalSync>;
 constructor(ctx:DurableObjectState,env:Env){super(ctx,env);const g=graph(env);this.#sync=createLogicalSync({store:new SQLiteStore(ctx.storage),workspace:env.WORKSPACE_ID,graphId:g,authenticate:async(actor,intent,credential)=>{if(!credential||typeof credential!=='object')return false;const c=credential as Record<string,unknown>;if(c.nodeId!==actor)return false;const r=await env.SYNC_NODE_IDENTITY!.authenticateIntent(env.WORKSPACE_ID,actor,c.token,c.sequence,c.proof,intent);return r?.workspace===env.WORKSPACE_ID&&r.nodeId===actor;},authorize:(...args)=>env.LOGICAL_POLICY!.authorize(...args),storeBlob:(...args)=>env.LOGICAL_STORAGE!.put(...args),readBlob:(...args)=>env.LOGICAL_STORAGE!.read(...args),sign:(...args)=>env.LOGICAL_SIGNER!.sign(...args),verifySignature:(...args)=>env.LOGICAL_SIGNER!.verify(...args),remoteApplyPermit:env.LOGICAL_REMOTE_APPLY_MODE==='reviewed'&&env.LOGICAL_REMOTE_APPLY_ISSUER?(...a)=>env.LOGICAL_REMOTE_APPLY_ISSUER!.issue(...a):undefined});}
 publish(...a:Parameters<ReturnType<typeof createLogicalSync>['publish']>){return this.#sync.publish(...a);}
 pull(...a:Parameters<ReturnType<typeof createLogicalSync>['pull']>){return this.#sync.pull(...a);}
 download(...a:Parameters<ReturnType<typeof createLogicalSync>['download']>){return this.#sync.download(...a);}
 authorizeLease(...a:Parameters<ReturnType<typeof createLogicalSync>['authorizeLease']>){return this.#sync.authorizeLease(...a);}
 currentMatchHeads(...a:Parameters<ReturnType<typeof createLogicalSync>['currentMatchHeads']>){return this.#sync.currentMatchHeads(...a);}
 currentApply(...a:Parameters<ReturnType<typeof createLogicalSync>['currentApply']>){return this.#sync.currentApply(...a);}
 revoke(node:string){return this.#sync.revoke(node);}
}
function registry(env:Env){graph(env);if(!env.LOGICAL_SYNC)throw Error('logical_sync_unconfigured');return env.LOGICAL_SYNC.getByName(env.WORKSPACE_ID);}
// Only Gate machine ingress, never the owner browser or storage worker.
export class LogicalDelivery extends WorkerEntrypoint<Env>{publish(...a:Parameters<LogicalSyncRegistry['publish']>){return registry(this.env).publish(...a);}pull(...a:Parameters<LogicalSyncRegistry['pull']>){return registry(this.env).pull(...a);}download(...a:Parameters<LogicalSyncRegistry['download']>){return registry(this.env).download(...a);}}
// Only the private storage worker, no data read/mutation API.
export class LogicalLeaseVerifier extends WorkerEntrypoint<Env>{authorizeLease(...a:Parameters<LogicalSyncRegistry['authorizeLease']>){return registry(this.env).authorizeLease(...a);}}
// Trusted private revocation fanout, never Gate browser or machine ingress.
export class LogicalRevoker extends WorkerEntrypoint<Env>{async revokeNode(workspace:string,node:string){if(workspace!==this.env.WORKSPACE_ID)throw Error("logical_revoke_denied");await registry(this.env).revoke(node);const result=await this.env.LOGICAL_POLICY_REVOKER!.revokeNode(workspace,node);if(result?.workspace!==workspace||result?.node!==node||result?.revoked!==true)throw Error("logical_policy_revocation_pending");if(this.env.LOGICAL_REMOTE_APPLY_MODE==="reviewed"){const mapping=await this.env.LOGICAL_MAPPING_REVOKER!.revokeNode(workspace,node);if(mapping?.workspace!==workspace||mapping?.node!==node||mapping?.revoked!==true)throw Error("logical_mapping_revocation_pending");}return {workspace,node,revoked:true};}}

// Private local-permit issuer only. No publish/download or public HTTP capability.
export class LogicalApplyEvidence extends WorkerEntrypoint<Env>{currentApply(...a:Parameters<LogicalSyncRegistry['currentApply']>){return registry(this.env).currentApply(...a);}}

// Private mapping validator only; no machine/owner raw head route.
export class LogicalMatchHeads extends WorkerEntrypoint<Env>{current(...a:Parameters<LogicalSyncRegistry['currentMatchHeads']>){return registry(this.env).currentMatchHeads(...a);}}
