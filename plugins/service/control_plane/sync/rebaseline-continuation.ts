// Private owner continuation: one final exact expired unsigned attempt per
// original physical root. No new capture/write/key authority is conferred.
import type {Store} from '../worker/src/types.ts';
import {digest,token,fetchAccessKeys} from '../worker/src/auth.ts';
import type {FetchKeys} from '../worker/src/auth.ts';
import {physicalHex} from './physical-delta-policy.ts';
import {legacyAssertion,legacyClientOptions,verifyLegacyGateOwner} from './legacy-gate-passkey-policy.ts';
import type {LegacyGateOwnerEnv} from './legacy-gate-passkey-policy.ts';
import {parseRebaselineReference} from './rebaseline-owner-view.ts';

const deny=()=>Error('rebaseline_continuation_denied');
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
const hash=/^[a-f0-9]{64}$/u, id=/^[A-Za-z0-9_-]{1,64}$/u;
export type ContinuationScope={
  workspace:string;sourceNode:string;graphId:string;operationId:string;
  preparationSHA256:string;candidateSHA256:string;proposalSHA256:string;
  priorPhysicalProvisionSHA256:string;headGeneration:number;headReceiptSHA256:string;
  baselineCurrentReceiptSHA256:string;targetSchemaSHA256:string;currentEvidenceSHA256:string;
};
export type Grant={scope:ContinuationScope;nextOperationId:string;continuationGrantSHA256:string;issuedAt:number;expiresAt:number;consumed:boolean};
type Pending={scope:ContinuationScope;intent:string;nonce:string;actor:string;jwtDigest:string;expiresAt:number;credentialId?:string};
export const continuationRootKey=(s:Pick<ContinuationScope,'workspace'|'sourceNode'|'priorPhysicalProvisionSHA256'>)=>
  'rebaseline:continuation-grant:'+JSON.stringify([s.workspace,s.sourceNode,s.priorPhysicalProvisionSHA256]);
const challengeKey=(s:ContinuationScope)=>'rebaseline:continuation-challenge:'+s.operationId;
export function validContinuationScope(s:ContinuationScope){
  return !!s&&Object.keys(s).length===13&&[s.workspace,s.sourceNode,s.graphId].every(v=>typeof v==='string'&&id.test(v))&&
    [s.operationId,s.preparationSHA256,s.candidateSHA256,s.proposalSHA256,s.priorPhysicalProvisionSHA256,s.headReceiptSHA256,
      s.baselineCurrentReceiptSHA256,s.targetSchemaSHA256,s.currentEvidenceSHA256].every(v=>typeof v==='string'&&hash.test(v))&&
    Number.isSafeInteger(s.headGeneration)&&s.headGeneration>=1;
}
export function readContinuationGrant(tx:Store,s:ContinuationScope,grantSHA:string,nowMs:number):Grant|null {
  if(!validContinuationScope(s)||!hash.test(grantSHA))return null;
  const g=tx.get<Grant>(continuationRootKey(s));
  return g&&g.consumed===false&&eq(g.scope,s)&&g.continuationGrantSHA256===grantSHA&&
    Number.isSafeInteger(g.issuedAt)&&Number.isSafeInteger(g.expiresAt)&&g.issuedAt<=nowMs&&g.expiresAt>nowMs&&
    g.expiresAt-g.issuedAt<=300000&&hash.test(g.nextOperationId)?g:null;
}
// Only called within the authority transaction AFTER exact candidate,
// custody/unsigned/current and exhausted-counter fences. No separate consume.
export function consumeContinuationGrant(tx:Store,s:ContinuationScope,grantSHA:string,nowMs:number):boolean {
  const g=readContinuationGrant(tx,s,grantSHA,nowMs);
  if(!g)return false;
  tx.put(continuationRootKey(s),{...g,consumed:true});
  return true;
}
interface Deps{
  store:Store;env:LegacyGateOwnerEnv;
  resolve(ref:unknown):Promise<ContinuationScope|null>;
  stillCurrent(tx:Store,scope:ContinuationScope):boolean;
  passkey:{beginMapping(intent:string,nonce:string,proof:unknown):Promise<unknown>;
    finishMapping(intent:string,nonce:string,proof:unknown,assertion:unknown):Promise<boolean>};
  now?:()=>number;fetchKeys?:FetchKeys;
}
export function createContinuationOwnerStepup(d:Deps){
  const now=d.now??Date.now;
  async function authorize(raw:unknown,proof:unknown){
    const ref=parseRebaselineReference(raw);
    const a=await verifyLegacyGateOwner(d.env,proof,{now,fetchKeys:d.fetchKeys??fetchAccessKeys,readOnly:true});
    const s=await d.resolve(ref);
    if(!s||!validContinuationScope(s)||s.workspace!==d.env.WORKSPACE_ID||s.operationId!==ref.operationId||
      s.sourceNode!==ref.sourceNode||s.proposalSHA256!==ref.proposalSHA256)throw deny();
    const intent=await digest(JSON.stringify(['wick:rebaseline-continuation-passkey:v1',a.actor,a.email,a.proof.origin,s]));
    return {s,a,intent};
  }
  async function begin(raw:unknown,proof:unknown){
    try{
      const {s,a,intent}=await authorize(raw,proof),nonce=token(),key=challengeKey(s);
      const row:Pending={scope:s,intent,nonce,actor:a.actor,jwtDigest:a.jwtDigest,expiresAt:now()+45000};
      d.store.atomic(tx=>{
        if(tx.get(continuationRootKey(s))!==undefined||!d.stillCurrent(tx,s))throw deny();
        const old=tx.get<Pending>(key);if(old&&old.expiresAt>now())throw deny();
        tx.put(key,row);
      });
      const options=legacyClientOptions(await d.passkey.beginMapping(intent,nonce,a.proof),a.rpId);
      d.store.atomic(tx=>{
        const old=tx.get<Pending>(key);
        if(!eq(old,row)||row.expiresAt<=now()||!d.stillCurrent(tx,s))throw deny();
        tx.put(key,{...row,credentialId:options.allowCredentials[0].id});
      });
      return options;
    }catch{return null;}
  }
  async function finish(raw:unknown,proof:unknown,assertion:unknown){
    try{
      const {s,a,intent}=await authorize(raw,proof),key=challengeKey(s),row=d.store.get<Pending>(key),converted=legacyAssertion(assertion);
      if(!row||row.expiresAt<=now()||row.intent!==intent||row.actor!==a.actor||row.jwtDigest!==a.jwtDigest||
        row.credentialId!==converted.id||!eq(row.scope,s)||d.store.get(continuationRootKey(s))!==undefined)throw deny();
      if(!await d.passkey.finishMapping(intent,row.nonce,a.proof,assertion))throw deny();
      const fresh=await authorize(raw,proof);
      if(!eq(fresh.s,s)||fresh.intent!==intent||fresh.a.jwtDigest!==a.jwtDigest)throw deny();
      const issuedAt=now(),expiresAt=issuedAt+300000;
      const continuationGrantSHA256=await physicalHex('wick/control-plane-rebaseline-continuation/v1\0'+JSON.stringify([s,issuedAt,expiresAt]));
      const nextOperationId=await physicalHex('wick/control-plane-rebaseline-native-continuation/v1\0'+s.operationId+'\0'+s.preparationSHA256+'\0'+continuationGrantSHA256);
      d.store.atomic(tx=>{
        if(!eq(tx.get(key),row)||row.expiresAt<=now()||tx.get(continuationRootKey(s))!==undefined||!d.stillCurrent(tx,s))throw deny();
        tx.remove(key);tx.put(continuationRootKey(s),{scope:s,nextOperationId,continuationGrantSHA256,issuedAt,expiresAt,consumed:false} satisfies Grant);
      });
      return {status:'approved' as const,operationId:s.operationId,preparationSHA256:s.preparationSHA256,
        proposalSHA256:s.proposalSHA256,continuationGrantSHA256,targetSchemaSHA256:s.targetSchemaSHA256,expiresAt:Math.floor(expiresAt/1000)};
    }catch{return null;}
  }
  return {begin,finish};
}
