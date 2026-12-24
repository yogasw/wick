import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';
import {SQLiteStore} from '../worker/src/store.ts';
import {createPrivateDatabaseJoinAuthority} from './database-join-authority.ts';
import type {PrivateJoinDeps} from './database-join-authority.ts';
import type {DatabaseJoinDecision,JoinRecipient,JoinIssueIntent,JoinOwnerProof,JoinResumeIntent} from '../worker/src/database-join.ts';
interface Env {
 WORKSPACE_ID:string; JOIN_GRAPH_ID?:string; JOIN_MODE?:string; JOIN_SIGNING_JWK?:string;
 JOIN_REGISTRY?:DurableObjectNamespace<JoinAuthorityRegistry>;
 JOIN_SOURCE_TRUST_SIGNER?:{sign:NonNullable<PrivateJoinDeps["signSourceTrust"]>;resume?:NonNullable<PrivateJoinDeps["signResumeSourceTrust"]>};
 JOIN_PASSKEY_REQUIRED?:string; JOIN_INVITATION_AUTHORIZATION?:{consume(i:JoinResumeIntent,p:JoinOwnerProof):Promise<boolean>};
 JOIN_OWNER_POLICY?:{verifyOwner:PrivateJoinDeps['verifyOwner']};
 JOIN_SOURCE_CUSTODY?:{strategyReady:PrivateJoinDeps['strategyReady'];verifiedSource:PrivateJoinDeps['verifiedSource']};
 JOIN_RECIPIENT_IDENTITY?:{verifyRecipient:PrivateJoinDeps['verifyRecipient']};
 SYNC_NODE_IDENTITY?:{authenticateIntent(workspace:string,node:string,token:unknown,sequence:unknown,proof:unknown,intent:string):Promise<{workspace:string,nodeId:string}|null>};
}
function verifiedGraph(env:Env){const g=env.JOIN_GRAPH_ID;if(env.JOIN_MODE!=='reviewed'||!env.WORKSPACE_ID||typeof g!=='string'||!/^[a-f0-9]{64}$/u.test(g)||!env.JOIN_OWNER_POLICY||!env.JOIN_SOURCE_CUSTODY||!env.JOIN_RECIPIENT_IDENTITY||!env.SYNC_NODE_IDENTITY||!env.JOIN_SIGNING_JWK)throw Error('join_authority_unconfigured');return g;}
export class JoinAuthorityRegistry extends DurableObject<Env>{
 #authority:Promise<ReturnType<typeof createPrivateDatabaseJoinAuthority>>;
 constructor(ctx:DurableObjectState,env:Env){super(ctx,env);const graphId=verifiedGraph(env);this.#authority=(async()=>{const jwk=JSON.parse(env.JOIN_SIGNING_JWK!) as JsonWebKey;if(jwk.kty!=='EC'||jwk.crv!=='P-256'||!jwk.x||!jwk.y||!jwk.d)throw Error('join_authority_unconfigured');const signingKey=await crypto.subtle.importKey('jwk',jwk,{name:'ECDSA',namedCurve:'P-256'},false,['sign']);const {kty,crv,x,y}=jwk;const verificationKey=await crypto.subtle.importKey('jwk',{kty,crv,x,y},{name:'ECDSA',namedCurve:'P-256'},false,['verify']);return createPrivateDatabaseJoinAuthority({store:new SQLiteStore(ctx.storage),graphId,signingKey,verificationKey,now:Date.now,signSourceTrust:env.JOIN_SOURCE_TRUST_SIGNER?(...a)=>env.JOIN_SOURCE_TRUST_SIGNER!.sign(...a):undefined,verifyResumeOwner:env.JOIN_PASSKEY_REQUIRED==="true"&&env.JOIN_INVITATION_AUTHORIZATION?(i,p)=>i.workspace===env.WORKSPACE_ID?env.JOIN_INVITATION_AUTHORIZATION!.consume(i,p):Promise.resolve(false):undefined,signResumeSourceTrust:env.JOIN_PASSKEY_REQUIRED==="true"&&typeof env.JOIN_SOURCE_TRUST_SIGNER?.resume==="function"?(...a)=>env.JOIN_SOURCE_TRUST_SIGNER!.resume!(...a):undefined,strategyReady:s=>env.JOIN_SOURCE_CUSTODY!.strategyReady(s),verifyOwner:(i,p)=>i.workspace===env.WORKSPACE_ID?env.JOIN_OWNER_POLICY!.verifyOwner(i,p):Promise.resolve(false),verifiedSource:(i,e)=>env.JOIN_SOURCE_CUSTODY!.verifiedSource(i,e),verifyRecipient:(d,r)=>env.JOIN_RECIPIENT_IDENTITY!.verifyRecipient(d,r),authenticateChallenge:async(workspace,node,intent,credential)=>{if(workspace!==env.WORKSPACE_ID||!credential||typeof credential!=='object')return false;const c=credential as Record<string,unknown>;if(c.nodeId!==node)return false;const a=await env.SYNC_NODE_IDENTITY!.authenticateIntent(workspace,node,c.token,c.sequence,c.proof,intent);return a?.workspace===workspace&&a.nodeId===node;}})})();}
 async sourceTrustFor(d:DatabaseJoinDecision){return (await this.#authority).sourceTrustFor(d);}async readiness(){return (await this.#authority).readiness();}async issue(i:JoinIssueIntent,p:JoinOwnerProof){return (await this.#authority).issue(i,p);}async queueJoin(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).queueJoin(d,r);}
 async resumeStatus(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).resumeStatus(d,r);}async resume(i:JoinResumeIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return (await this.#authority).resume(i,d,r,p);}
 async challengeSource(w:string,a:string,c:unknown){return (await this.#authority).challengeSource(w,a,c);}async challengeRecipient(w:string,a:string,c:unknown){return (await this.#authority).challengeRecipient(w,a,c);}async offerChallenge(w:string,a:string,b:string,c:unknown){return (await this.#authority).offerChallenge(w,a,b,c);}async answerChallenge(w:string,a:string,b:string,c:unknown){return (await this.#authority).answerChallenge(w,a,b,c);}async verifiedPossession(d:DatabaseJoinDecision,r:JoinRecipient){return (await this.#authority).verifiedPossession(d,r);}async readyLogical(workspace:string,node:string){return (await this.#authority).readyLogical(workspace,node);}async revokePossession(node:string){return (await this.#authority).revokePossession(node);}
}
function registry(env:Env){verifiedGraph(env);if(!env.JOIN_REGISTRY)throw Error('join_authority_unconfigured');return env.JOIN_REGISTRY.getByName(env.WORKSPACE_ID);}
// Gate owner pairing / exact registry claim only, no challenge or grants.
export class PrivateJoinAuthority extends WorkerEntrypoint<Env>{sourceTrustFor(d:DatabaseJoinDecision){return registry(this.env).sourceTrustFor(d);}readiness(){return registry(this.env).readiness();}issue(i:JoinIssueIntent,p:JoinOwnerProof){return registry(this.env).issue(i,p);}queueJoin(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).queueJoin(d,r);}resumeStatus(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).resumeStatus(d,r);}resume(i:JoinResumeIntent,d:DatabaseJoinDecision,r:JoinRecipient,p:JoinOwnerProof){return registry(this.env).resume(i,d,r,p);}}
// Dedicated machine proof-v1 handler only.
export class PrivateJoinChallenge extends WorkerEntrypoint<Env>{challengeSource(w:string,a:string,c:unknown){return registry(this.env).challengeSource(w,a,c);}challengeRecipient(w:string,a:string,c:unknown){return registry(this.env).challengeRecipient(w,a,c);}offerChallenge(w:string,a:string,b:string,c:unknown){return registry(this.env).offerChallenge(w,a,b,c);}answerChallenge(w:string,a:string,b:string,c:unknown){return registry(this.env).answerChallenge(w,a,b,c);}}
// Private custody/artifact runner only. This is proof, not storage grant.
export class PrivateJoinPossession extends WorkerEntrypoint<Env>{verifiedPossession(d:DatabaseJoinDecision,r:JoinRecipient){return registry(this.env).verifiedPossession(d,r);}}
// Private revocation fanout only.
export class PrivateJoinRevoker extends WorkerEntrypoint<Env>{async revokeNode(workspace:string,node:string){if(workspace!==this.env.WORKSPACE_ID)throw Error("join_revoke_denied");await registry(this.env).revokePossession(node);return {workspace,node,revoked:true};}}


// Only the private logical cohort issuer, not the public Gate or machine
// edge, may read the exact owner-approved, possession-verified pair.
export class PrivateJoinCohortEvidence extends WorkerEntrypoint<Env>{readyLogical(workspace:string,node:string){return registry(this.env).readyLogical(workspace,node);}}
