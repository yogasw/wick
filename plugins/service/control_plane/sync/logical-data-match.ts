// Private comparison foundation. It is not a route, permission, or sync
// trigger. Callers must authenticate each node's core attestation and
// resolve the current owner-approved mapping and authoritative record heads.
// Only aggregate evidence leaves this function; no record IDs or commitments.
import type {LogicalRecordKey} from './logical-policy.ts';
const datasets=['connector','connector-account','connector-setting','connector-definition','shared-setting'] as const;
const id=/^[A-Za-z0-9._-]{1,128}$/,digest=/^[a-f0-9]{64}$/;
const maxRecords=1024;
const textID=(v:unknown):v is string=>typeof v==='string'&&id.test(v);
const hash=(v:unknown):v is string=>typeof v==='string'&&digest.test(v);
const exact=(v:unknown,keys:string[])=>!!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
export type MatchHead={key:LogicalRecordKey;revision:string;deleted:boolean;commitment:string};
export type MatchScope={workspace:string;graphId:string;epoch:number;mappingDigest:string;source:string;recipient:string;records:LogicalRecordKey[]};
export type MatchEvidence={workspace:string;graphId:string;epoch:number;mappingDigest:string;node:string;at:number;heads:MatchHead[];signature:string};
export type CurrentMatchHead={key:LogicalRecordKey;revisions:string[]};
export type ComponentMatch={dataset:LogicalRecordKey['dataset'];expected:number;matched:number;pending:number;conflicts:number;different:number};
export type MatchResult={state:'not-verified'|'matching'|'different'|'match';components:ComponentMatch[];checkedAt:number};
type Deps={
 scope:MatchScope;now:()=>number;
 // Independently verify signatures, live enrollment, current authorization,
 // and that the commitment is derived from the core's actual applied record.
 verify:(e:Readonly<MatchEvidence>)=>Promise<boolean>;
 // Must return a fresh authority view for this exact mapping, not a historic
 // inbox page or delivery count. May return empty revision arrays.
 current:()=>Promise<CurrentMatchHead[]>;
};
const key=(k:LogicalRecordKey)=>JSON.stringify([k.dataset,k.id]);
const validKey=(k:LogicalRecordKey)=>exact(k,['dataset','id'])&&datasets.includes(k.dataset)&&textID(k.id);
function validScope(s:MatchScope){
 return exact(s,['workspace','graphId','epoch','mappingDigest','source','recipient','records'])&&textID(s.workspace)&&hash(s.graphId)&&Number.isSafeInteger(s.epoch)&&s.epoch>0&&hash(s.mappingDigest)&&textID(s.source)&&textID(s.recipient)&&s.source!==s.recipient&&Array.isArray(s.records)&&s.records.length>0&&s.records.length<=maxRecords&&s.records.every(validKey)&&new Set(s.records.map(key)).size===s.records.length;
}
function currentMap(raw:CurrentMatchHead[],allowed:Set<string>){
 if(!Array.isArray(raw)||raw.length!==allowed.size)throw Error('invalid match authority view');
 const map=new Map<string,string[]>();
 for(const row of raw){
  if(!exact(row,['key','revisions'])||!validKey(row.key)||!allowed.has(key(row.key))||map.has(key(row.key))||!Array.isArray(row.revisions)||row.revisions.length>maxRecords||!row.revisions.every(hash)||new Set(row.revisions).size!==row.revisions.length)throw Error('invalid match authority view');
  map.set(key(row.key),[...row.revisions].sort());
 }
 return map;
}
function evidenceMap(e:MatchEvidence,node:string,s:MatchScope,allowed:Set<string>,now:number){
 if(!exact(e,['workspace','graphId','epoch','mappingDigest','node','at','heads','signature'])||e.workspace!==s.workspace||e.graphId!==s.graphId||e.epoch!==s.epoch||e.mappingDigest!==s.mappingDigest||e.node!==node||!Number.isSafeInteger(e.at)||e.at>now||now-e.at>120_000||typeof e.signature!=='string'||!e.signature||e.signature.length>1024||!Array.isArray(e.heads)||e.heads.length>allowed.size)throw Error('invalid match evidence');
 const map=new Map<string,MatchHead>();
 for(const h of e.heads){
  if(!exact(h,['key','revision','deleted','commitment'])||!validKey(h.key)||!allowed.has(key(h.key))||map.has(key(h.key))||!hash(h.revision)||typeof h.deleted!=='boolean'||!hash(h.commitment))throw Error('invalid match evidence');
  map.set(key(h.key),h);
 }
 return map;
}
export async function compareVerifiedReplicaHeads(d:Deps,source:MatchEvidence,recipient:MatchEvidence):Promise<MatchResult>{
 const checkedAt=d.now();
 const unavailable:MatchResult={state:'not-verified',components:[],checkedAt};
 try{
  const s=structuredClone(d.scope);
  if(!Number.isSafeInteger(checkedAt)||!validScope(s))return unavailable;
  const a=structuredClone(source),b=structuredClone(recipient);
  const allowed=new Set(s.records.map(key));
  const first=currentMap(await d.current(),allowed);
  const am=evidenceMap(a,s.source,s,allowed,checkedAt),bm=evidenceMap(b,s.recipient,s,allowed,checkedAt);
  if(await d.verify(a)!==true||await d.verify(b)!==true)return unavailable;
  const second=currentMap(await d.current(),allowed);
  if([...first].some(([k,v])=>JSON.stringify(v)!==JSON.stringify(second.get(k)))||!Number.isSafeInteger(d.now())||d.now()<checkedAt||d.now()-Math.min(a.at,b.at)>120_000)return unavailable;
  const components=new Map<LogicalRecordKey['dataset'],ComponentMatch>();
  for(const record of s.records){
   const c=components.get(record.dataset)??{dataset:record.dataset,expected:0,matched:0,pending:0,conflicts:0,different:0};
   c.expected++;
   const k=key(record),live=second.get(k)!,x=am.get(k),y=bm.get(k);
   if(live.length>1)c.conflicts++;
   else if(live.length!==1||!x||!y||x.revision!==live[0]||y.revision!==live[0])c.pending++;
   else if(x.deleted!==y.deleted||x.commitment!==y.commitment)c.different++;
   else c.matched++;
   components.set(record.dataset,c);
  }
  const result=[...components.values()].sort((a,b)=>a.dataset.localeCompare(b.dataset));
  const state=result.some(c=>c.conflicts||c.different)?'different':result.some(c=>c.pending)?'matching':'match';
  return {state,components:result,checkedAt};
 }catch{return unavailable;}
}

// Bound aggregate output before it reaches the Gate owner response.
export function validMatchResult(raw:unknown,now:number):raw is MatchResult{
 const r=raw as MatchResult;
 if(!exact(r,['state','components','checkedAt'])||!['not-verified','matching','different','match'].includes(r.state)||!Number.isSafeInteger(r.checkedAt)||r.checkedAt>now||now-r.checkedAt>120000||!Array.isArray(r.components)||r.components.length>datasets.length)return false;
 if(r.state==='not-verified')return r.components.length===0;
 if(!r.components.length||new Set(r.components.map(c=>c.dataset)).size!==r.components.length)return false;
 if(r.components.some(c=>!exact(c,['dataset','expected','matched','pending','conflicts','different'])||!datasets.includes(c.dataset)||![c.expected,c.matched,c.pending,c.conflicts,c.different].every(n=>Number.isSafeInteger(n)&&n>=0&&n<=maxRecords)||c.expected===0||c.matched+c.pending+c.conflicts+c.different!==c.expected))return false;
 const state=r.components.some(c=>c.conflicts||c.different)?'different':r.components.some(c=>c.pending)?'matching':'match';
 return state===r.state;
}
