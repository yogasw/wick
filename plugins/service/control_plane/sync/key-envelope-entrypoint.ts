// Distinct private capabilities. No public fetch, R2 bucket, raw key material,
// presigned URL, or grant signer. Never bind the policy manager to a node.
import {DurableObject,WorkerEntrypoint} from "cloudflare:workers";
import {SQLiteStore} from "../worker/src/store.ts";
import {createKeyEnvelopeRegistry} from "./key-envelope-registry.ts";
interface Env {
  WORKSPACE_ID:string;
  KEY_ENVELOPE_ENABLED?:string;
  KEY_ENVELOPE_REGISTRY?:DurableObjectNamespace<KeyEnvelopeRegistry>;
  SYNC_NODE_IDENTITY?:{
    authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>;
    isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>;
  };
}
export class KeyEnvelopeRegistry extends DurableObject<Env>{
  private records:ReturnType<typeof createKeyEnvelopeRegistry>;
  constructor(ctx:DurableObjectState,env:Env){
    super(ctx,env);
    this.records=createKeyEnvelopeRegistry({
      store:new SQLiteStore(ctx.storage),
      authenticate:async(workspace,actor,intent,credential:any)=>{
        if(env.KEY_ENVELOPE_ENABLED!=="true"||workspace!==env.WORKSPACE_ID||!env.SYNC_NODE_IDENTITY||credential?.nodeId!==actor)return false;
        const identity=await env.SYNC_NODE_IDENTITY.authenticateIntent(workspace,actor,credential.token,credential.sequence,credential.proof,intent);
        return identity?.workspace===workspace&&identity?.nodeId===actor;
      },
      live:async(workspace,node)=>env.KEY_ENVELOPE_ENABLED==="true"&&workspace===env.WORKSPACE_ID&&await env.SYNC_NODE_IDENTITY?.isProofRegisteredAndNotRevoked(workspace,node)===true,
    });
  }
  private check(scope:unknown){
    if(this.env.KEY_ENVELOPE_ENABLED!=="true"||!scope||typeof scope!=="object"||(scope as {workspace?:unknown}).workspace!==this.env.WORKSPACE_ID)throw Error("key_envelope_unavailable");
  }
  initialApproved(scope:unknown){this.check(scope);return this.records.initialApproved(scope);}
  setPolicy(...args:Parameters<typeof this.records.setPolicy>){this.check(args[0]);return this.records.setPolicy(...args);}
  publish(...args:Parameters<typeof this.records.publish>){this.check(args[0]);return this.records.publish(...args);}
  read(...args:Parameters<typeof this.records.read>){this.check(args[0]);return this.records.read(...args);}
  committed(...args:Parameters<typeof this.records.committed>){this.check(args[0]);return this.records.committed(...args);}
  resolveCommitted(...args:Parameters<typeof this.records.resolveCommitted>){this.check(args[0]);return this.records.resolveCommitted(...args);}
}
function registry(env:Env){
  if(env.KEY_ENVELOPE_ENABLED!=="true"||!env.WORKSPACE_ID||!env.KEY_ENVELOPE_REGISTRY)throw Error("key_envelope_unavailable");
  return env.KEY_ENVELOPE_REGISTRY.getByName(env.WORKSPACE_ID);
}
export class KeyEnvelopePolicyManager extends WorkerEntrypoint<Env>{
  setPolicy(...args:Parameters<KeyEnvelopeRegistry["setPolicy"]>){return registry(this.env).setPolicy(...args);}
  initialApproved(scope:unknown){return registry(this.env).initialApproved(scope);}
}
export class KeyEnvelopePublisher extends WorkerEntrypoint<Env>{
  publish(...args:Parameters<KeyEnvelopeRegistry["publish"]>){return registry(this.env).publish(...args);}
}
export class KeyEnvelopeRecipient extends WorkerEntrypoint<Env>{
  read(...args:Parameters<KeyEnvelopeRegistry["read"]>){return registry(this.env).read(...args);}
}
export class KeyEnvelopeReadiness extends WorkerEntrypoint<Env>{
  committed(...args:Parameters<KeyEnvelopeRegistry["committed"]>){return registry(this.env).committed(...args);}
  resolveCommitted(...args:Parameters<KeyEnvelopeRegistry["resolveCommitted"]>){return registry(this.env).resolveCommitted(...args);}
}
