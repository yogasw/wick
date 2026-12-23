// Local integration candidate. Named private RPC capabilities only.
import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {SQLiteStore} from "../worker/src/store.ts";
import {createChunkProgress} from "./chunk-progress.ts";
type Phase="stage"|"promote"|"verify";
interface Env {
  WORKSPACE_ID:string;
  CHUNK_PROGRESS?:DurableObjectNamespace<ChunkProgressRegistry>;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
  CHUNK_STORAGE?:{transfer(phase:Phase,entry:unknown,lease:string,body?:Uint8Array):Promise<unknown>};
  CHUNK_RECEIPT_SIGNER?:{signClaims(claims:readonly (string|number)[]):Promise<string>};
}
export class ChunkProgressRegistry extends DurableObject<Env> {
  progress:ReturnType<typeof createChunkProgress>;
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);
    this.progress=createChunkProgress({
      store:new SQLiteStore(ctx.storage),
      authenticate:async(workspace,sender,intent,cred:any)=>{
        if(workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||!cred||cred.nodeId!==sender)return false;
        const identity=await env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,sender,cred.token,cred.sequence,cred.proof,intent);
        return identity?.workspace===workspace&&identity?.nodeId===sender;
      },
      live:async(workspace,node)=>workspace===env.WORKSPACE_ID&&await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,node)===true,
      transfer:async(...args)=>{if(!env.CHUNK_STORAGE)throw Error("chunk_storage_unconfigured");return env.CHUNK_STORAGE.transfer(...args);},
      sign:async(claims)=>{if(!env.CHUNK_RECEIPT_SIGNER)throw Error("chunk_signer_unconfigured");return env.CHUNK_RECEIPT_SIGNER.signClaims(claims);},
    });
  }
  setRule(p:any,enabled:boolean){if(p?.workspace!==this.env.WORKSPACE_ID)throw Error("chunk_scope_invalid");return this.progress.setRule(p,enabled);}
  begin(...args:Parameters<typeof this.progress.begin>){return this.progress.begin(...args);}
  receipt(...args:Parameters<typeof this.progress.receipt>){return this.progress.receipt(...args);}
  operation(...args:Parameters<typeof this.progress.operation>){return this.progress.operation(...args);}
  status(...args:Parameters<typeof this.progress.status>){return this.progress.status(...args);}
  commit(...args:Parameters<typeof this.progress.commit>){return this.progress.commit(...args);}
  authorizeLease(...args:Parameters<typeof this.progress.authorizeLease>){return this.progress.authorizeLease(...args);}
}
function registry(env:Env){
  if(!env.CHUNK_PROGRESS||!env.WORKSPACE_ID)throw Error("chunk_authority_unconfigured");
  return env.CHUNK_PROGRESS.getByName(env.WORKSPACE_ID);
}
// Bind only to trusted owner policy manager, never storage or browser.
export class ChunkPolicyManager extends WorkerEntrypoint<Env>{
  setRule(...args:Parameters<ChunkProgressRegistry["setRule"]>){return registry(this.env).setRule(...args);}
}
// Bind to authenticated private transport only. No storage keys or grants.
export class ChunkCoordinator extends WorkerEntrypoint<Env>{
  begin(...args:Parameters<ChunkProgressRegistry["begin"]>){return registry(this.env).begin(...args);}
  receipt(...args:Parameters<ChunkProgressRegistry["receipt"]>){return registry(this.env).receipt(...args);}
  operation(...args:Parameters<ChunkProgressRegistry["operation"]>){return registry(this.env).operation(...args);}
  status(...args:Parameters<ChunkProgressRegistry["status"]>){return registry(this.env).status(...args);}
  commit(...args:Parameters<ChunkProgressRegistry["commit"]>){return registry(this.env).commit(...args);}
}
export class ChunkLeaseVerifier extends WorkerEntrypoint<Env>{
  authorizeLease(...args:Parameters<ChunkProgressRegistry["authorizeLease"]>){return registry(this.env).authorizeLease(...args);}
}
