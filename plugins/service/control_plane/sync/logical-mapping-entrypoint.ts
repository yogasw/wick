import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createLogicalMappingRegistry,canonicalMappingProposal,canonicalConnectorCatalog} from './logical-mapping-registry.ts';
import type {SignedMappingApproval,MappingAttestation,CatalogPair} from './logical-mapping-registry.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import type {SignedCohort} from './logical-cohort.ts';
import type {LogicalJoinGrant} from './logical-policy.ts';
import type {DeliveryView} from './logical-sync.ts';
import type {MatchEvidence,MatchScope,CurrentMatchHead} from './logical-data-match.ts';
interface Env{WORKSPACE_ID:string;
    REBASELINE_OWNER_APPROVAL_ENABLED?:string;
    REBASELINE_SOURCE_NODE_ID?:string;
    REBASELINE_VALIDATOR_NODE_ID?:string;
    LOGICAL_MATCH_ENABLED?:string;
    LOGICAL_MATCH_HEADS?:{current(scope:MatchScope):Promise<CurrentMatchHead[]>};
    LOGICAL_JOIN_EVIDENCE?:{readyLogical(workspace:string,node:string):Promise<CatalogPair>};
    LOGICAL_COHORT_ISSUER?:{issue(workspace:string,node:string):Promise<SignedCohort>};
    LOGICAL_SYNC_MODE?:string;
    LOGICAL_SYNC_GRAPH_ID?:string;
    LOGICAL_MAPPING_REGISTRY?:DurableObjectNamespace<LogicalMappingRegistry>;
    LOGICAL_OWNER_POLICY_PUBLIC_JWK?:string;
    LOGICAL_RECEIPT_PUBLIC_JWK?:string;
    LOGICAL_REMOTE_APPLY_PUBLIC_JWK?:string;
    SYNC_NODE_IDENTITY?:{authenticateIntent?(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,
      intent:string):Promise<{workspace:string,nodeId:string}|null>;
      isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>}}
async function pinned(raw:string|undefined){if(!raw)throw Error('mapping_unconfigured');const jwk=JSON.parse(raw) as JsonWebKey;if(jwk.kty!=='EC'||jwk.crv!=='P-256'||jwk.d||!jwk.x||!jwk.y)throw Error('mapping_unconfigured');const pin=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},true,['verify']);const pub=await crypto.subtle.exportKey('spki',pin) as ArrayBuffer;const fingerprint=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',pub)),x=>x.toString(16).padStart(2,'0')).join('');return {pin,fingerprint};}
export class LogicalMappingRegistry extends DurableObject<Env>{
 async #registry(){const e=this.env,g=e.LOGICAL_SYNC_GRAPH_ID;if(e.LOGICAL_SYNC_MODE!=='reviewed'||!g||!e.WORKSPACE_ID||!e.SYNC_NODE_IDENTITY)throw Error('mapping_unconfigured');const [o,r,p]=await Promise.all([pinned(e.LOGICAL_OWNER_POLICY_PUBLIC_JWK),pinned(e.LOGICAL_RECEIPT_PUBLIC_JWK),pinned(e.LOGICAL_REMOTE_APPLY_PUBLIC_JWK)]);if(new Set([o.fingerprint,r.fingerprint,p.fingerprint]).size!==3)throw Error('mapping_unconfigured');return createLogicalMappingRegistry({store:new SQLiteStore(this.ctx.storage),workspace:e.WORKSPACE_ID,graph:g,ownerPin:o.pin,ownerFingerprint:o.fingerprint,receiptFingerprint:r.fingerprint,remoteFingerprint:p.fingerprint,requireCandidate:true,live:(...a)=>e.SYNC_NODE_IDENTITY!.isProofRegisteredAndNotRevoked(...a),currentMatchHeads:e.LOGICAL_MATCH_ENABLED==='true'&&e.LOGICAL_MATCH_HEADS?s=>e.LOGICAL_MATCH_HEADS!.current(s):undefined});}
  #guardedNodes() {
    const e = this.env
    return e.REBASELINE_OWNER_APPROVAL_ENABLED === 'true' &&
      e.REBASELINE_SOURCE_NODE_ID &&
      e.REBASELINE_VALIDATOR_NODE_ID
      ? [e.REBASELINE_SOURCE_NODE_ID, e.REBASELINE_VALIDATOR_NODE_ID]
      : []
  }
  async #currentPair(w: string, n: string) {
    const nodes = this.#guardedNodes()
    if (!nodes.includes(n)) return undefined
    if (!this.env.LOGICAL_JOIN_EVIDENCE) throw Error('mapping_unavailable')
    const pair = await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w, n)
    if (
      pair.decision.workspace !== w ||
      pair.decision.sourceNode !== nodes[0] ||
      pair.recipient.nodeId !== nodes[1]
    )
      throw Error('mapping_denied')
    return pair
  }
  async propose(w: string, n: string, p: unknown) {
    return (await this.#registry()).propose(w, n, p, await this.#currentPair(w, n))
  }
 async catalog(w:string,n:string,p:unknown){if(!this.env.LOGICAL_JOIN_EVIDENCE)throw Error('catalog_unavailable');const pair=await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w,n);return (await this.#registry()).catalog(pair,n,p);}
 async catalogUnion(w:string,n:string){if(!this.env.LOGICAL_JOIN_EVIDENCE)throw Error('catalog_unavailable');const pair=await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w,n);return (await this.#registry()).catalogUnion(pair,n);}
 async candidates(w:string){
  const nodes=this.#guardedNodes(),r=await this.#registry();
  if(!nodes.length)return r.candidates(w);
  try{return r.candidates(w,await this.#currentPair(w,nodes[0]));}
  catch{return r.candidates(w,undefined,nodes);}
 }
 async summary(w:string,source:string,recipient:string){if(!this.env.LOGICAL_JOIN_EVIDENCE)throw Error("mapping_unavailable");const pair=await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w,source);if(pair.decision.workspace!==w||pair.decision.sourceNode!==source||pair.recipient.nodeId!==recipient)throw Error("mapping_denied");return (await this.#registry()).summary(pair);}
 async attestMatch(w:string,n:string,e:MatchEvidence){if(this.env.LOGICAL_MATCH_ENABLED!=='true'||!this.env.LOGICAL_JOIN_EVIDENCE)throw Error('match_unavailable');const pair=await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w,n);return (await this.#registry()).attestMatch(pair,n,e);}
 async matchSummary(w:string,source:string,recipient:string,freshAfter?:number){if(this.env.LOGICAL_MATCH_ENABLED!=='true'||!this.env.LOGICAL_JOIN_EVIDENCE)throw Error('match_unavailable');const pair=await this.env.LOGICAL_JOIN_EVIDENCE.readyLogical(w,source);if(pair.decision.sourceNode!==source||pair.recipient.nodeId!==recipient)throw Error('match_denied');return (await this.#registry()).matchSummary(pair,freshAfter);}
 async register(a:SignedMappingApproval){
  return (await this.#registry()).register(a,await this.#currentPair(a.approval.workspace,a.approval.node));
 }
 async authorizeMappings(g:LogicalJoinGrant){
  try{return (await this.#registry()).authorizeMappings(g,
    await this.#currentPair(g.decision.workspace,g.decision.sourceNode));
      }catch{return false;}
 }
 async joinPlan(d:DatabaseJoinDecision,r:JoinRecipient){
  return (await this.#registry()).joinPlan(d,r,await this.#currentPair(d.workspace,d.sourceNode));
 }
 async expectation(v:DeliveryView,a?:MappingAttestation){
  // Revalidate only managed successor nodes; old data application cannot
  // proceed on an archived pair or incomplete successor restore.
  try{return (await this.#registry()).expectation(v,a,
    await this.#currentPair(this.env.WORKSPACE_ID,v.recipient.node));
      }catch{return null;}
 }
 async approved(w:string,n:string,h:string){
  return (await this.#registry()).approved(w,n,h,await this.#currentPair(w,n));
 }
 async revokeNode(w:string,n:string){return (await this.#registry()).revokeNode(w,n);}
}
function registry(e:Env){if(e.LOGICAL_SYNC_MODE!=='reviewed'||!e.LOGICAL_MAPPING_REGISTRY||!e.WORKSPACE_ID)throw Error('mapping_unconfigured');return e.LOGICAL_MAPPING_REGISTRY.getByName(e.WORKSPACE_ID);}
export class LogicalMappingManager extends WorkerEntrypoint<Env>{register(a:SignedMappingApproval){return registry(this.env).register(a);}}
export class LogicalMappingVerifier extends WorkerEntrypoint<Env>{authorizeMappings(g:LogicalJoinGrant){return registry(this.env).authorizeMappings(g);}expectation(v:DeliveryView,a?:MappingAttestation){return registry(this.env).expectation(v,a);}}
export class LogicalMappingRevoker extends WorkerEntrypoint<Env>{revokeNode(w:string,n:string){return registry(this.env).revokeNode(w,n);}}

// Read-only approved policy lookup, only the authenticated delivery worker
// may hold this private capability.
export class LogicalMappingApprovedReader extends WorkerEntrypoint<Env>{approved(w:string,n:string,h:string){return registry(this.env).approved(w,n,h);}}


// The candidate ingress independently authenticates native proof-v1 and
// binds the exact public proposal hash; no owner signature may be minted here.
export class LogicalMappingCandidateWriter extends WorkerEntrypoint<Env>{propose(w:string,n:string,p:unknown){return registry(this.env).propose(w,n,p);}}
export class LogicalMappingCandidateReader extends WorkerEntrypoint<Env>{candidates(w:string){return registry(this.env).candidates(w);}summary(w:string,source:string,recipient:string){return registry(this.env).summary(w,source,recipient);}matchSummary(w:string,source:string,recipient:string,freshAfter?:number){return registry(this.env).matchSummary(w,source,recipient,freshAfter);}}


// Private device-read/proposal capability. Always verify exact enrolled
// proof here, independently of the internet-facing machine adapter.
export class LogicalMappingSetupDelivery extends WorkerEntrypoint<Env>{
 async #access(raw:unknown,cred:unknown,action:string){
  const e=this.env,i=raw as Record<string,unknown>,c=cred as Record<string,unknown>;
  if(!i||typeof i!=='object'||Object.keys(i).length!==4||!c||typeof c!=='object'||Object.keys(c).length!==4||i.action!==action||i.workspace!==e.WORKSPACE_ID||typeof i.workspace!=='string'||typeof i.actor_node!=='string'||!/^[A-Za-z0-9._-]{1,128}$/u.test(i.actor_node)||typeof i.reference!=='string'||!/^[a-f0-9]{64}$/u.test(i.reference)||c.nodeId!==i.actor_node||typeof c.token!=='string'||!Number.isSafeInteger(c.sequence)||Number(c.sequence)<1||typeof c.proof!=='string'||c.proof.length!==86||!e.SYNC_NODE_IDENTITY?.authenticateIntent)throw Error('mapping_setup_denied');
  const intent={action,workspace:i.workspace,actor_node:i.actor_node,reference:i.reference};
  const verified=await e.SYNC_NODE_IDENTITY.authenticateIntent(i.workspace,i.actor_node,c.token,c.sequence,c.proof,JSON.stringify(intent));
  if(verified?.workspace!==i.workspace||verified?.nodeId!==i.actor_node||await e.SYNC_NODE_IDENTITY.isProofRegisteredAndNotRevoked(i.workspace,i.actor_node)!==true)throw Error('mapping_setup_denied');
  return intent;
 }
 async propose(i:unknown,c:unknown,raw:string){
  const a=await this.#access(i,c,'logical_mapping_propose');
  if(typeof raw!=='string'||new TextEncoder().encode(raw).length>65536)throw Error('mapping_setup_denied');
  const h=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(raw))),x=>x.toString(16).padStart(2,'0')).join('');
  if(h!==a.reference)throw Error('mapping_setup_denied');const p=canonicalMappingProposal(JSON.parse(raw),a.workspace);
  return registry(this.env).propose(a.workspace,a.actor_node,p);
 }
 async catalog(i:unknown,c:unknown,raw:string){
  const a=await this.#access(i,c,'logical_mapping_catalog');
  if(typeof raw!=='string'||new TextEncoder().encode(raw).length>131072)throw Error('mapping_setup_denied');
  const h=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(raw))),x=>x.toString(16).padStart(2,'0')).join('');
  if(h!==a.reference)throw Error('mapping_setup_denied');return registry(this.env).catalog(a.workspace,a.actor_node,canonicalConnectorCatalog(JSON.parse(raw),a.workspace));
 }
 async attestMatch(i:unknown,c:unknown,raw:string){
  const a=await this.#access(i,c,'logical_mapping_match');
  if(typeof raw!=='string'||new TextEncoder().encode(raw).length>262144)throw Error('match_denied');
  const h=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',new TextEncoder().encode(raw))),x=>x.toString(16).padStart(2,'0')).join('');
  if(h!==a.reference)throw Error('match_denied');return registry(this.env).attestMatch(a.workspace,a.actor_node,JSON.parse(raw));
 }
 async union(i:unknown,c:unknown){const a=await this.#access(i,c,'logical_mapping_union');return registry(this.env).catalogUnion(a.workspace,a.actor_node);}
 async read(i:unknown,c:unknown){const a=await this.#access(i,c,'logical_mapping_read');return registry(this.env).approved(a.workspace,a.actor_node,a.reference);}
 async cohort(i:unknown,c:unknown){
  const a=await this.#access(i,c,'logical_mapping_cohort');
  if(!this.env.LOGICAL_COHORT_ISSUER)throw Error('cohort_unavailable');
  await registry(this.env).approved(a.workspace,a.actor_node,a.reference);
  const cohort=await this.env.LOGICAL_COHORT_ISSUER.issue(a.workspace,a.actor_node);
  if(cohort?.claims?.node!==a.actor_node||cohort.claims.workspace!==a.workspace||!cohort.claims.members.some(m=>m.node===a.actor_node&&m.policySHA256===a.reference))throw Error('cohort_unavailable');
  await registry(this.env).approved(a.workspace,a.actor_node,a.reference);return cohort;
 }

}


// Private cohort issuer only; no mutation or signing capability.
export class LogicalMappingJoinPlan extends WorkerEntrypoint<Env>{joinPlan(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).joinPlan(d,r);}}
