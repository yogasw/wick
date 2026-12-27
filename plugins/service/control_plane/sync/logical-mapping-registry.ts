// Private owner-approved mapping authority. It stores only stable record IDs,
// a local policy commitment and the enrolled core signing public key. Local
// IDs, owner UUIDs, expected labels and config values never leave the device.
import {parseRecoveryPublic} from '../worker/src/database-join.ts';
import type {Store} from '../worker/src/types.ts';
import type {DatabaseJoinDecision,JoinRecipient} from '../worker/src/database-join.ts';
import type {LogicalJoinGrant} from './logical-policy.ts';
import type {DeliveryView} from './logical-sync.ts';
import {goJSON} from './logical-apply-permit.ts';
import {compareVerifiedReplicaHeads} from './logical-data-match.ts';
import type {MatchEvidence,MatchScope,MatchResult,CurrentMatchHead} from './logical-data-match.ts';
const enc=new TextEncoder(),hash=/^[a-f0-9]{64}$/u,id=/^[A-Za-z0-9._-]{1,128}$/u,deny=()=>Error('logical_mapping_denied');
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
const eq=(a:unknown,b:unknown)=>goJSON(a)===goJSON(b);
type Key={dataset:string,id:string};
export type OwnerMappingApproval={workspace:string,graph:string,node:string,recoveryFingerprint:string,epoch:number,policySHA256:string,grantFingerprint:string,receiptFingerprint:string,remoteFingerprint:string,recordKeys:Key[]};
export type SignedMappingApproval={approval:OwnerMappingApproval,signature:string,grantPublicDER:string,recoveryPublic:string};
export type MappingClaims={workspace:string,graph:string,node:string,recipientFingerprint:string,epoch:number,key:Key,sourceNode:string,revisionId:string,receiptSHA256:string,mappingDigest:string,issuedAt:number,expiresAt:number};
export type MappingAttestation={claims:MappingClaims,signature:string};
export interface MappingRegistryDeps{
 store:Store;workspace:string;graph:string;receiptFingerprint:string;remoteFingerprint:string;
 ownerPin:CryptoKey;ownerFingerprint:string;
 live:(workspace:string,node:string)=>Promise<boolean>;
 now?:()=>number;requireCandidate?:boolean;
 currentMatchHeads?:(scope:MatchScope)=>Promise<CurrentMatchHead[]>;
}
const pending=(node:string)=>'mapping:candidate:'+node;
const record=(node:string)=>'mapping:approved:'+node,revoke=(node:string)=>'mapping:revoked:'+node;
const fields=(x:unknown,ks:string[])=>!!x&&typeof x==='object'&&!Array.isArray(x)&&Object.keys(x).length===ks.length&&ks.every(k=>Object.hasOwn(x,k));
const validKey=(k:Key)=>fields(k,['dataset','id'])&&id.test(k.id)&&((k.dataset==='connector'||(k.dataset==='connector-setting'||k.dataset==='connector-definition')&&hash.test(k.id))||k.dataset==='shared-setting'&&k.id==='config_groups_collapsed');
function decode(v:string,max:number){if(typeof v!=='string'||!(/^[A-Za-z0-9_-]+$/u.test(v))||v.length>Math.ceil(max*4/3))throw deny();const raw=Uint8Array.from(atob(v.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));if(raw.length>max||btoa(String.fromCharCode(...raw)).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'')!==v)throw deny();return raw;}
export function normalizeApproval(a:OwnerMappingApproval):OwnerMappingApproval{
 if(!fields(a,['workspace','graph','node','recoveryFingerprint','epoch','policySHA256','grantFingerprint','receiptFingerprint','remoteFingerprint','recordKeys'])||![a.workspace,a.node].every(v=>typeof v==='string'&&id.test(v))||![a.graph,a.recoveryFingerprint,a.policySHA256,a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint].every(v=>typeof v==='string'&&hash.test(v))||!Number.isSafeInteger(a.epoch)||a.epoch<1||!Array.isArray(a.recordKeys)||!a.recordKeys.length||a.recordKeys.length>1024||!a.recordKeys.every(validKey)||new Set(a.recordKeys.map(k=>JSON.stringify([k.dataset,k.id]))).size!==a.recordKeys.length)throw deny();
 return {workspace:a.workspace,graph:a.graph,node:a.node,recoveryFingerprint:a.recoveryFingerprint,epoch:a.epoch,policySHA256:a.policySHA256,grantFingerprint:a.grantFingerprint,receiptFingerprint:a.receiptFingerprint,remoteFingerprint:a.remoteFingerprint,recordKeys:a.recordKeys.map(k=>({dataset:k.dataset,id:k.id}))};
}

export type ConnectorCatalog={workspace:string,graph:string,node:string,epoch:number,keys:Key[]};
export function canonicalConnectorCatalog(raw:unknown,workspace:string):ConnectorCatalog{
 if(!fields(raw,['workspace','graph','node','epoch','keys']))throw deny();const c=raw as ConnectorCatalog;
 if(c.workspace!==workspace||!hash.test(c.graph)||!id.test(c.node)||!Number.isSafeInteger(c.epoch)||c.epoch<1||!Array.isArray(c.keys)||c.keys.length>256||!c.keys.every((k,i)=>validKey(k)&&(k.dataset==='connector'||k.dataset==='connector-setting'||k.dataset==='connector-definition')&&hash.test(k.id)&&(i===0||c.keys[i-1].dataset<k.dataset||c.keys[i-1].dataset===k.dataset&&c.keys[i-1].id<k.id)))throw deny();
 if(c.keys.some(k=>(k.dataset==='connector-setting'||k.dataset==='connector-definition')&&!c.keys.some(p=>p.dataset==='connector'&&p.id===k.id)))throw deny();
 return {workspace:c.workspace,graph:c.graph,node:c.node,epoch:c.epoch,keys:c.keys.map(k=>({dataset:k.dataset,id:k.id}))};
}
export type CatalogPair = {
  decision: DatabaseJoinDecision
  recipient: JoinRecipient
  successor?: { oldDecision: DatabaseJoinDecision; epoch: 2; previewSHA256: string }
}
type SuccessorFence = {
  oldDigest: string
  newDigest: string
  oldTicketHash: string
  newTicketHash: string
  epoch: 2
  previewSHA256: string
  nodes: string[]
}
type CatalogEntry = { pairDigest: string; catalog: ConnectorCatalog }
export type MappingOwnerProposal={approval:OwnerMappingApproval,grantPublicDER:string,recoveryPublic:string};
export function canonicalMappingProposal(raw:unknown,workspace:string):MappingOwnerProposal{
 if(!fields(raw,['approval','grantPublicDER','recoveryPublic']))throw deny();
 const v=raw as MappingOwnerProposal,a=normalizeApproval(v.approval);
 if(a.workspace!==workspace)throw deny();decode(v.grantPublicDER,4096);if(decode(v.recoveryPublic,1216).length!==1216)throw deny();
 return {approval:a,grantPublicDER:v.grantPublicDER,recoveryPublic:v.recoveryPublic};
}
export async function mappingProposalDigest(p:MappingOwnerProposal){return sha(enc.encode('wick/replica-mapping-proposal/v1\0'+goJSON(p)));}
function normalizeClaims(a:MappingClaims):MappingClaims{
 if(!fields(a,['workspace','graph','node','recipientFingerprint','epoch','key','sourceNode','revisionId','receiptSHA256','mappingDigest','issuedAt','expiresAt'])||![a.workspace,a.node,a.sourceNode].every(x=>typeof x==='string'&&id.test(x))||![a.graph,a.recipientFingerprint,a.revisionId,a.receiptSHA256,a.mappingDigest].every(x=>typeof x==='string'&&hash.test(x))||!validKey(a.key)||!Number.isSafeInteger(a.epoch)||a.epoch<1||!Number.isSafeInteger(a.issuedAt)||!Number.isSafeInteger(a.expiresAt))throw deny();
 return {workspace:a.workspace,graph:a.graph,node:a.node,recipientFingerprint:a.recipientFingerprint,epoch:a.epoch,key:{dataset:a.key.dataset,id:a.key.id},sourceNode:a.sourceNode,revisionId:a.revisionId,receiptSHA256:a.receiptSHA256,mappingDigest:a.mappingDigest,issuedAt:a.issuedAt,expiresAt:a.expiresAt};
}
async function verify(pin:CryptoKey,domain:string,v:unknown,s:string){const raw=decode(s,64);return raw.length===64&&await crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},pin,raw,enc.encode(domain+goJSON(v)));}
export function createLogicalMappingRegistry(d:MappingRegistryDeps){
 const now=d.now??Date.now;
 function active(tx:Store,n:string){return !tx.get(revoke(n));}
 function get(n:string){return d.store.get<SignedMappingApproval>(record(n));}
 const catalogKey=(n:string)=>'mapping:catalog:'+n;
 async function pairScope(pair: CatalogPair, node: string) {
   const q = pair.decision,
     r = pair.recipient
   if (
     q.workspace !== d.workspace ||
     q.graphId !== d.graph ||
     q.strategy !== 'logical-merge' ||
     q.sourceNode === r.nodeId ||
     ![q.sourceNode, r.nodeId].includes(node) ||
     (await d.live(d.workspace, q.sourceNode)) !== true ||
     (await d.live(d.workspace, r.nodeId)) !== true
   )
     throw deny()
   const nodes = [q.sourceNode, r.nodeId],
     digest = await sha(enc.encode(goJSON({ decision: q, recipient: r })))
   if (!pair.successor) return { digest, nodes, epoch: 1 }
   const { oldDecision: o, epoch, previewSHA256 } = pair.successor
   if (
     epoch !== 2 ||
     !hash.test(previewSHA256) ||
     o.workspace !== q.workspace ||
     o.graphId !== q.graphId ||
     o.sourceNode !== q.sourceNode ||
     o.dataset !== q.dataset ||
     o.strategy !== q.strategy ||
     o.ticketHash === q.ticketHash ||
     o.manifestDigest === q.manifestDigest ||
     o.receiptDigest === q.receiptDigest ||
     q.generation !== 1 ||
     q.keyEpoch <= o.keyEpoch
   )
     throw deny()
   const fence: SuccessorFence = {
     oldDigest: await sha(enc.encode(goJSON({ decision: o, recipient: r }))),
     newDigest: digest,
     oldTicketHash: o.ticketHash,
     newTicketHash: q.ticketHash,
     epoch,
     previewSHA256,
     nodes,
   }
   return { digest, nodes, epoch, fence }
 }
 function unionIn(tx:Store,n:string,other:string,digest:string,epoch:number){
  const a=tx.get<CatalogEntry>(catalogKey(n)),b=tx.get<CatalogEntry>(catalogKey(other));
  if(!active(tx,n)||!active(tx,other))throw deny();
  if(!a||!b)return null;
  if(a.pairDigest!==digest||b.pairDigest!==digest||a.catalog.epoch!==epoch||b.catalog.epoch!==epoch)throw deny();
  const keys=Array.from(new Map([...a.catalog.keys,...b.catalog.keys].map(k=>[k.dataset+":"+k.id,k])).values()).sort((l,r)=>l.dataset<r.dataset?-1:l.dataset>r.dataset?1:l.id<r.id?-1:l.id>r.id?1:0);
  if(keys.length<1||keys.length>256)throw deny();return keys;
 }
 const fenceKey = (node: string) => 'mapping:successor-fence:' + node
 const historyKey = (digest: string, node: string, kind: 'catalog' | 'candidate') =>
   'mapping:history:' + digest + ':' + node + ':' + kind
 type PairScope = Awaited<ReturnType<typeof pairScope>>
 function requirePairFence(tx: Store, p: PairScope) {
   for (const n of p.nodes) {
     if (
       !active(tx, n) ||
       (!p.fence ? tx.get(fenceKey(n)) !== undefined : !eq(tx.get(fenceKey(n)), p.fence))
     )
       throw deny()
   }
 }
 // Atomic local archive only: old approvals are never replaced implicitly.
 function advanceCatalogPair(tx: Store, p: PairScope) {
   if (!p.fence) {
     requirePairFence(tx, p)
     return
   }
   const f = p.fence,
     existing = p.nodes.map((n) => tx.get(fenceKey(n)))
   if (existing.some((x) => x !== undefined)) {
     requirePairFence(tx, p)
     return
   }
   const old = p.nodes.map((n) => tx.get<CatalogEntry>(catalogKey(n)))
   const candidates = p.nodes.map((n) => tx.get<Candidate>(pending(n)))
   for (let i = 0; i < p.nodes.length; i++) {
     const n = p.nodes[i],
       c = old[i],
       candidate = candidates[i]
     if (
       !active(tx, n) ||
       tx.get(record(n)) ||
       (c && (c.pairDigest !== f.oldDigest || c.catalog.node !== n || c.catalog.epoch !== 1))
     )
       throw deny()
     if (candidate) {
       const a = candidate.proposal.approval
       const other = p.nodes[1 - i]
       const keys = c && old[1 - i] ? unionIn(tx, n, other, f.oldDigest, 1) : null
       if (
         !keys ||
         a.workspace !== d.workspace ||
         a.graph !== d.graph ||
         a.node !== n ||
         a.epoch !== 1 ||
         !eq(a.recordKeys, keys)
       )
         throw deny()
     }
   }
   for (let i = 0; i < p.nodes.length; i++) {
     const n = p.nodes[i]
     for (const [kind, value] of [
       ['catalog', old[i]],
       ['candidate', candidates[i]],
     ] as const) {
       if (!value) continue
       const archive = historyKey(f.oldDigest, n, kind),
         retained = tx.get(archive)
       if (retained !== undefined && !eq(retained, value)) throw deny()
       tx.put(archive, value)
       tx.remove(kind === 'catalog' ? catalogKey(n) : pending(n))
     }
     tx.put(fenceKey(n), f)
   }
 }
 function checkPairScope(tx: Store, node: string, a: OwnerMappingApproval, p?: PairScope) {
   const f = tx.get<SuccessorFence>(fenceKey(node))
   if (p) {
     requirePairFence(tx, p)
     if (
       a.epoch !== p.epoch ||
       (tx.get<CatalogEntry>(catalogKey(node))?.pairDigest !== p.digest && p.fence)
     )
       throw deny()
   } else if (f) throw deny()
   if (f) {
     if (a.epoch !== f.epoch) throw deny()
     for (const member of f.nodes) {
       const prior = tx.get<Candidate>(historyKey(f.oldDigest, member, 'candidate'))
       if (prior?.proposal.approval.grantFingerprint === a.grantFingerprint) throw deny()
       if (member !== node) {
         const other = tx.get<Candidate>(pending(member))?.proposal.approval ??
           tx.get<SignedMappingApproval>(record(member))?.approval
         if (other?.grantFingerprint === a.grantFingerprint) throw deny()
       }
     }
   }
 }
 async function catalog(pair:CatalogPair,node:string,raw:unknown){
  const c=canonicalConnectorCatalog(raw,d.workspace),p=await pairScope(pair,node);
  if(c.node!==node||c.graph!==d.graph||c.epoch!==p.epoch)throw deny();
  return d.store.atomic(tx=>{advanceCatalogPair(tx,p);if(!active(tx,node)||tx.get(record(node)))throw deny();const entry={pairDigest:p.digest,catalog:c},old=tx.get<CatalogEntry>(catalogKey(node));
   if(old&&!eq(old,entry))throw deny();tx.put(catalogKey(node),entry);return {status:'accepted'};});
 }
 async function catalogUnion(pair:CatalogPair,node:string){
  const p=await pairScope(pair,node),other=p.nodes.find(n=>n!==node)!;
  return d.store.atomic(tx=>{requirePairFence(tx,p);const keys=unionIn(tx,node,other,p.digest,p.epoch);return keys?{status:'ready',keys}:{status:'waiting',keys:[]};});
 }
 function checkCatalogScope(tx:Store,node:string,keys:Key[]){
  const own=tx.get<CatalogEntry>(catalogKey(node));if(!own)return; // legacy reviewed manual mappings
  const matches=tx.list<CatalogEntry>('mapping:catalog:',65).filter(([,v])=>v.pairDigest===own.pairDigest&&v.catalog.node!==node);
  if(matches.length!==1)throw deny();
  const expected=unionIn(tx,node,matches[0][1].catalog.node,own.pairDigest,own.catalog.epoch);
  if(!expected||!eq(keys,expected))throw deny();
 }
 type Candidate={proposal:MappingOwnerProposal,expiresAt:number};
 // Owner dashboard only: no record IDs, fingerprints, policies or credentials.
 // The initial catalog comparison is not proof of current application data.
 async function summary(pair:CatalogPair){
  const source=pair.decision.sourceNode,recipient=pair.recipient.nodeId,scope=await pairScope(pair,source);
  return d.store.atomic(tx=>{
   requirePairFence(tx,scope);
   const a=tx.get<CatalogEntry>(catalogKey(source)),b=tx.get<CatalogEntry>(catalogKey(recipient));
   if(a&&a.pairDigest!==scope.digest||b&&b.pairDigest!==scope.digest)throw deny();
   const stage=(node:string)=>tx.get<SignedMappingApproval>(record(node))?'approved':(tx.get<Candidate>(pending(node))?.expiresAt??0)>now()?'awaiting-owner':'waiting-catalog';
   const keys=(c:CatalogEntry)=>new Set(c.catalog.keys.map(k=>JSON.stringify([k.dataset,k.id])));
   let matchedRecords:number|null=null,catalogMatch:'waiting'|'matched'|'different'='waiting';
   if(a&&b){const left=keys(a),right=keys(b);matchedRecords=[...left].filter(k=>right.has(k)).length;catalogMatch=matchedRecords===left.size&&matchedRecords===right.size?'matched':'different';}
   return {source:stage(source),recipient:stage(recipient),catalogMatch,sourceRecords:a?.catalog.keys.length??null,recipientRecords:b?.catalog.keys.length??null,matchedRecords}
  })
 }
 async function propose(workspace:string,node:string,raw:unknown,pair?:CatalogPair){
  const p=canonicalMappingProposal(raw,workspace),a=p.approval,scope=pair?await pairScope(pair,node):undefined;
  if(workspace!==d.workspace||node!==a.node||a.graph!==d.graph||a.receiptFingerprint!==d.receiptFingerprint||a.remoteFingerprint!==d.remoteFingerprint||new Set([a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint,d.ownerFingerprint]).size!==4||await d.live(workspace,node)!==true)throw deny();
  const recovery=await parseRecoveryPublic(p.recoveryPublic);if(recovery?.recoveryFingerprint!==a.recoveryFingerprint)throw deny();
  const rawDER=decode(p.grantPublicDER,4096);if(await sha(rawDER)!==a.grantFingerprint)throw deny();
  await crypto.subtle.importKey('spki',rawDER,{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
  return d.store.atomic(tx=>{if(!active(tx,node))throw deny();checkPairScope(tx,node,a,scope);checkCatalogScope(tx,node,a.recordKeys);const approved=tx.get<SignedMappingApproval>(record(node));
   if(approved){if(!eq({approval:approved.approval,grantPublicDER:approved.grantPublicDER,recoveryPublic:approved.recoveryPublic},p))throw deny();return {status:'approved',policySHA256:a.policySHA256};}
   const old=tx.get<Candidate>(pending(node));if(old&&old.expiresAt>now()&&!eq(old.proposal,p))throw deny();
   const list=tx.list<Candidate>('mapping:candidate:',65);for(const [k,v] of list)if(v.expiresAt<=now())tx.remove(k);
   if(!old&&tx.list('mapping:candidate:',65).length>=64)throw deny();
   tx.put(pending(node),{proposal:p,expiresAt:now()+15*60_000});return {status:'awaiting-owner',policySHA256:a.policySHA256};});
 }
 // Private owner wrapper only; no credentials or private mapping state.
 async function candidates(workspace:string,pair?:CatalogPair,excluded:string[]=[]){
  if(workspace!==d.workspace)throw deny();const rows=d.store.list<Candidate>('mapping:candidate:',65);if(rows.length>64)throw deny();const result:Candidate[]=[];
  for(const [,c] of rows){
   const a=c.proposal.approval;
   if(excluded.includes(a.node)||c.expiresAt<=now()||!active(d.store,a.node)||await d.live(workspace,a.node)!==true)continue;
   try{
    const scope=pair&&[pair.decision.sourceNode,pair.recipient.nodeId].includes(a.node)?
      await pairScope(pair,a.node):undefined;
    d.store.atomic(tx=>{checkPairScope(tx,a.node,a,scope);checkCatalogScope(tx,a.node,a.recordKeys);});
    result.push(c);
   }catch{/* stale or incomplete pair is not an owner action */}
  }
  return result;
 }
 async function register(raw:SignedMappingApproval,pair?:CatalogPair){
  if(!fields(raw,['approval','signature','grantPublicDER','recoveryPublic']))throw deny();const a=normalizeApproval(raw.approval);
  if(a.workspace!==d.workspace||a.graph!==d.graph||a.receiptFingerprint!==d.receiptFingerprint||a.remoteFingerprint!==d.remoteFingerprint||new Set([a.grantFingerprint,a.receiptFingerprint,a.remoteFingerprint,d.ownerFingerprint]).size!==4||await d.live(d.workspace,a.node)!==true)throw deny();
  const recovery=await parseRecoveryPublic(raw.recoveryPublic);if(recovery?.recoveryFingerprint!==a.recoveryFingerprint)throw deny();
  const bytes=decode(raw.grantPublicDER,4096);if(await sha(bytes)!==a.grantFingerprint)throw deny();
  await crypto.subtle.importKey('spki',bytes,{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
  if(await verify(d.ownerPin,'wick/replica-owner-policy/v1\0',a,raw.signature)!==true)throw deny();
  const scope=pair?await pairScope(pair,a.node):undefined;
  const entry={approval:a,signature:raw.signature,grantPublicDER:raw.grantPublicDER,recoveryPublic:raw.recoveryPublic};
  return d.store.atomic(tx=>{if(!active(tx,a.node))throw deny();checkPairScope(tx,a.node,a,scope);checkCatalogScope(tx,a.node,a.recordKeys);const old=tx.get<SignedMappingApproval>(record(a.node));
   if(old){if(!eq(old.approval,entry.approval)||old.grantPublicDER!==entry.grantPublicDER||old.recoveryPublic!==entry.recoveryPublic)throw deny();return {node:a.node,status:'already_registered'};}
   const candidate=tx.get<Candidate>(pending(a.node));if(d.requireCandidate&&(!candidate||candidate.expiresAt<=now()||!eq(candidate.proposal,{approval:a,grantPublicDER:entry.grantPublicDER,recoveryPublic:entry.recoveryPublic})))throw deny();tx.put(record(a.node),entry);tx.remove(pending(a.node));return {node:a.node,status:'registered'};});
 }
 async function authorizeMappings(g:LogicalJoinGrant,pair?:CatalogPair){
  try{const a=get(g.decision.sourceNode),b=get(g.recipient.nodeId);if(!a||!b||g.decision.workspace!==d.workspace||g.decision.graphId!==d.graph||a.approval.recoveryFingerprint!==g.sourceRecoveryFingerprint||b.approval.recoveryFingerprint!==g.recipient.recoveryFingerprint||a.approval.epoch!==g.epoch||b.approval.epoch!==g.epoch)return false;
   const scope=pair?await pairScope(pair,g.decision.sourceNode):undefined;
   if(pair&&(!eq(pair.decision,g.decision)||!eq(pair.recipient,g.recipient)))return false;
   if(g.epoch!==1&&(!scope?.fence||g.epoch!==scope.epoch))return false;
   const covers=(x:SignedMappingApproval)=>g.records.length===x.approval.recordKeys.length&&g.records.every(k=>x.approval.recordKeys.some(r=>eq(r,k)));
   if(!covers(a)||!covers(b)||await d.live(d.workspace,a.approval.node)!==true||await d.live(d.workspace,b.approval.node)!==true)return false;
   return d.store.atomic(tx=>{
    checkPairScope(tx,a.approval.node,a.approval,scope);
    checkPairScope(tx,b.approval.node,b.approval,scope);
    return active(tx,a.approval.node)&&active(tx,b.approval.node)&&eq(a,tx.get(record(a.approval.node)))&&eq(b,tx.get(record(b.approval.node)));
   });
  }catch{return false;}
 }
 // Derive a complete pair plan only after both independent owner mappings
 // exist and cover the same exact record set. The policy authority still
 // verifies original invitation, source baseline and hybrid possession.
 async function joinPlan(decision:DatabaseJoinDecision,recipient:JoinRecipient,pair?:CatalogPair){
  const a=get(decision.sourceNode),b=get(recipient.nodeId);
  if(!a||!b||decision.workspace!==d.workspace||decision.graphId!==d.graph||decision.strategy!=='logical-merge'||b.recoveryPublic!==recipient.recoveryPublic||b.approval.recoveryFingerprint!==recipient.recoveryFingerprint||a.approval.epoch!==b.approval.epoch||a.approval.recordKeys.length!==b.approval.recordKeys.length)throw deny();
  const records=a.approval.recordKeys.slice().sort((x,y)=>x.dataset<y.dataset?-1:x.dataset>y.dataset?1:x.id<y.id?-1:x.id>y.id?1:0);
  if(!records.every(k=>b.approval.recordKeys.some(r=>eq(k,r))))throw deny();
  const grant:LogicalJoinGrant={decision,recipient,sourceRecoveryFingerprint:a.approval.recoveryFingerprint,epoch:a.approval.epoch,records:records as LogicalJoinGrant['records']};
  if(await authorizeMappings(grant,pair)!==true)throw deny();
  const pairDigest=await sha(enc.encode(goJSON({decision,recipient})));
  return d.store.atomic(tx=>{if(!active(tx,a.approval.node)||!active(tx,b.approval.node)||!eq(a,tx.get(record(a.approval.node)))||!eq(b,tx.get(record(b.approval.node))))throw deny();
   if(tx.get(catalogKey(a.approval.node))||tx.get(catalogKey(b.approval.node))){const keys=unionIn(tx,a.approval.node,b.approval.node,pairDigest,a.approval.epoch);if(!keys||!eq(keys,records))throw deny();}
   return {grant,members:[a,b].sort((x,y)=>x.approval.node<y.approval.node?-1:1).map(x=>({node:x.approval.node,recoveryFingerprint:x.approval.recoveryFingerprint,grantEpoch:x.approval.epoch,recoveryPublic:x.recoveryPublic,policySHA256:x.approval.policySHA256}))};});
 }
 const matchKey=(node:string)=>'mapping:match-evidence:'+node;
 async function matchScope(pair:CatalogPair):Promise<MatchScope>{
  const plan=await joinPlan(pair.decision,pair.recipient,pair),g=plan.grant;
  const mappingDigest=await sha(enc.encode(goJSON(['wick-replica-match-scope-v1',d.workspace,d.graph,g.epoch,plan.members.map(m=>m.node),g.records])));
  return {workspace:d.workspace,graphId:d.graph,epoch:g.epoch,mappingDigest,source:pair.decision.sourceNode,recipient:pair.recipient.nodeId,records:g.records};
 }
 async function verifyMatch(scope:MatchScope,e:MatchEvidence):Promise<boolean>{
  try{
   if(!fields(e,['workspace','graphId','epoch','mappingDigest','node','at','heads','signature'])||e.workspace!==scope.workspace||e.graphId!==scope.graphId||e.epoch!==scope.epoch||e.mappingDigest!==scope.mappingDigest||![scope.source,scope.recipient].includes(e.node)||!Number.isSafeInteger(e.at)||e.at>now()||now()-e.at>120_000||!Array.isArray(e.heads)||e.heads.length>scope.records.length)return false;
   const a=get(e.node);if(!a||a.approval.epoch!==scope.epoch||a.approval.recordKeys.length!==scope.records.length||!scope.records.every(k=>a.approval.recordKeys.some(r=>eq(r,k)))||await d.live(d.workspace,e.node)!==true)return false;
   const seen=new Set<string>();
   for(const h of e.heads){
    if(!fields(h,['key','revision','deleted','commitment'])||!validKey(h.key)||!scope.records.some(k=>eq(k,h.key))||seen.has(goJSON(h.key))||!hash.test(h.revision)||h.deleted!==false||h.commitment!==await sha(enc.encode('wick/verified-record-revision/v1\0'+h.revision)))return false;
    seen.add(goJSON(h.key));
   }
   const pin=await crypto.subtle.importKey('spki',decode(a.grantPublicDER,4096),{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
   const claims={workspace:e.workspace,graphId:e.graphId,epoch:e.epoch,mappingDigest:e.mappingDigest,node:e.node,at:e.at,heads:e.heads};
   if(await verify(pin,'wick/replica-match/v1\0',claims,e.signature)!==true)return false;
   return d.store.atomic(tx=>active(tx,scope.source)&&active(tx,scope.recipient)&&eq(a,tx.get(record(e.node)))&&now()-e.at<=120_000);
  }catch{return false;}
 }
 async function attestMatch(pair:CatalogPair,node:string,raw:MatchEvidence){
  if(!d.currentMatchHeads||node!==raw?.node)throw deny();
  const e=structuredClone(raw),scope=await matchScope(pair);
  if(!await verifyMatch(scope,e))throw deny();
  return d.store.atomic(tx=>{
   if(!active(tx,scope.source)||!active(tx,scope.recipient))throw deny();
   const prior=tx.get<MatchEvidence>(matchKey(node));
   if(prior&&e.at<=prior.at&&!eq(prior,e))throw deny();
   tx.put(matchKey(node),e);
   return {status:'accepted'};
  });
 }
 async function matchSummary(pair:CatalogPair,freshAfter?:number):Promise<MatchResult>{
  const unavailable:MatchResult={state:'not-verified',components:[],checkedAt:now()};
  if(!d.currentMatchHeads||freshAfter!==undefined&&(!Number.isSafeInteger(freshAfter)||freshAfter<0||freshAfter>now()))return unavailable;
  try{
   const scope=await matchScope(pair);
   const a=d.store.get<MatchEvidence>(matchKey(scope.source)),b=d.store.get<MatchEvidence>(matchKey(scope.recipient));
   if(!a||!b||freshAfter!==undefined&&(a.at<freshAfter||b.at<freshAfter))return unavailable;
   const result=await compareVerifiedReplicaHeads({scope,now,verify:e=>verifyMatch(scope,e),current:()=>d.currentMatchHeads!(scope)},a,b);
   if(!eq(scope,await matchScope(pair)))return unavailable;
   return d.store.atomic(tx=>{
    const source=tx.get<MatchEvidence>(matchKey(scope.source)),recipient=tx.get<MatchEvidence>(matchKey(scope.recipient));
    if(!source||!recipient||!active(tx,scope.source)||!active(tx,scope.recipient)||!eq(a,source)||!eq(b,recipient))return unavailable;
    return result;
   });
  }catch{return unavailable;}
 }
 async function expectation(v:DeliveryView,raw?:MappingAttestation,pair?:CatalogPair){
  try{if(!raw||!fields(raw,['claims','signature']))return null;const c=normalizeClaims(raw.claims),a=get(c.node);
   if(!a||c.workspace!==d.workspace||c.graph!==d.graph||v.graphId!==d.graph||c.node!==v.recipient.node||c.recipientFingerprint!==v.recipient.recoveryFingerprint||c.epoch!==v.recipient.grantEpoch||c.revisionId!==v.revisionId||c.sourceNode!==v.revision.actor||!eq(c.key,v.revision.key)||c.receiptSHA256!==await sha(enc.encode(goJSON({body:v.receipt.body,signature:v.receipt.signature})))||c.issuedAt<=0||c.issuedAt>now()||c.expiresAt<=now()||c.expiresAt-c.issuedAt>30_000||a.approval.recoveryFingerprint!==c.recipientFingerprint||a.approval.epoch!==c.epoch||!a.approval.recordKeys.some(k=>eq(k,c.key))||await d.live(d.workspace,c.node)!==true||await d.live(d.workspace,c.sourceNode)!==true)return null;
   const p=pair?await pairScope(pair,c.node):undefined;
   const pin=await crypto.subtle.importKey('spki',decode(a.grantPublicDER,4096),{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
   if(await verify(pin,'wick/replica-mapping-attestation/v1\0',c,raw.signature)!==true)return null;
   return d.store.atomic(tx=>{checkPairScope(tx,c.node,a.approval,p);return active(tx,c.node)&&active(tx,c.sourceNode)&&eq(a,tx.get(record(c.node)))&&c.expiresAt>now()?c.mappingDigest:null;});
  }catch{return null;}
 }
 // A device can retrieve only its exact previously approved public policy.
 async function approved(workspace:string,node:string,policySHA256:string,pair?:CatalogPair){
  if(workspace!==d.workspace||!id.test(node)||!hash.test(policySHA256))throw deny();const a=get(node);
  if(!a||a.approval.policySHA256!==policySHA256||await d.live(workspace,node)!==true)throw deny();
  const p=pair?await pairScope(pair,node):undefined;
  return d.store.atomic(tx=>{checkPairScope(tx,node,a.approval,p);if(!active(tx,node)||!eq(a,tx.get(record(node))))throw deny();return a;});
 }
 function revokeNode(workspace:string,node:string){if(workspace!==d.workspace||!id.test(node))throw deny();d.store.atomic(tx=>tx.put(revoke(node),true));return {workspace,node,revoked:true};}
 return {attestMatch,matchSummary,register,authorizeMappings,expectation,revokeNode,approved,propose,candidates,joinPlan,catalog,catalogUnion,summary};
}
