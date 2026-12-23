import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createLogicalMappingRegistry} from './logical-mapping-registry.ts';
import type {SignedMappingApproval,MappingAttestation} from './logical-mapping-registry.ts';
import type {LogicalJoinGrant} from './logical-policy.ts';
import type {DeliveryView} from './logical-sync.ts';
interface Env{WORKSPACE_ID:string;LOGICAL_SYNC_MODE?:string;LOGICAL_SYNC_GRAPH_ID?:string;LOGICAL_MAPPING_REGISTRY?:DurableObjectNamespace<LogicalMappingRegistry>;LOGICAL_OWNER_POLICY_PUBLIC_JWK?:string;LOGICAL_RECEIPT_PUBLIC_JWK?:string;LOGICAL_REMOTE_APPLY_PUBLIC_JWK?:string;SYNC_NODE_IDENTITY?:{isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>}}
async function pinned(raw:string|undefined){if(!raw)throw Error('mapping_unconfigured');const jwk=JSON.parse(raw) as JsonWebKey;if(jwk.kty!=='EC'||jwk.crv!=='P-256'||jwk.d||!jwk.x||!jwk.y)throw Error('mapping_unconfigured');const pin=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);const pub=await crypto.subtle.exportKey('spki',pin) as ArrayBuffer;const fingerprint=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',pub)),x=>x.toString(16).padStart(2,'0')).join('');return {pin,fingerprint};}
export class LogicalMappingRegistry extends DurableObject<Env>{
 async #registry(){const e=this.env,g=e.LOGICAL_SYNC_GRAPH_ID;if(e.LOGICAL_SYNC_MODE!=='reviewed'||!g||!e.WORKSPACE_ID||!e.SYNC_NODE_IDENTITY)throw Error('mapping_unconfigured');const [o,r,p]=await Promise.all([pinned(e.LOGICAL_OWNER_POLICY_PUBLIC_JWK),pinned(e.LOGICAL_RECEIPT_PUBLIC_JWK),pinned(e.LOGICAL_REMOTE_APPLY_PUBLIC_JWK)]);if(new Set([o.fingerprint,r.fingerprint,p.fingerprint]).size!==3)throw Error('mapping_unconfigured');return createLogicalMappingRegistry({store:new SQLiteStore(this.ctx.storage),workspace:e.WORKSPACE_ID,graph:g,ownerPin:o.pin,ownerFingerprint:o.fingerprint,receiptFingerprint:r.fingerprint,remoteFingerprint:p.fingerprint,live:(...a)=>e.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(...a)});}
 async register(a:SignedMappingApproval){return (await this.#registry()).register(a);}
 async authorizeMappings(g:LogicalJoinGrant){return (await this.#registry()).authorizeMappings(g);}
 async expectation(v:DeliveryView,a?:MappingAttestation){return (await this.#registry()).expectation(v,a);}
 async revokeNode(w:string,n:string){return (await this.#registry()).revokeNode(w,n);}
}
function registry(e:Env){if(e.LOGICAL_SYNC_MODE!=='reviewed'||!e.LOGICAL_MAPPING_REGISTRY||!e.WORKSPACE_ID)throw Error('mapping_unconfigured');return e.LOGICAL_MAPPING_REGISTRY.getByName(e.WORKSPACE_ID);}
export class LogicalMappingManager extends WorkerEntrypoint<Env>{register(a:SignedMappingApproval){return registry(this.env).register(a);}}
export class LogicalMappingVerifier extends WorkerEntrypoint<Env>{authorizeMappings(g:LogicalJoinGrant){return registry(this.env).authorizeMappings(g);}expectation(v:DeliveryView,a?:MappingAttestation){return registry(this.env).expectation(v,a);}}
export class LogicalMappingRevoker extends WorkerEntrypoint<Env>{revokeNode(w:string,n:string){return registry(this.env).revokeNode(w,n);}}
