// Private logical multi-writer R2 delivery. Independent of physical backups.
// No public route or implicit join grant: authenticated membership and exact
// per-record portability grants are checked by a separate policy authority.
import type {Store} from '../worker/src/types.ts';
import type {MappingAttestation} from './logical-mapping-registry.ts';
import type {SignedApplyPermit} from './logical-apply-permit.ts';
import type {MatchScope,CurrentMatchHead} from './logical-data-match.ts';
const id=/^[A-Za-z0-9._-]{1,128}$/u,hash=/^[a-f0-9]{64}$/u;
const deny=()=>Error('logical_sync_not_authorized');
const enc=new TextEncoder();
const maxEvents=4096,maxBody=8192,maxWrap=4096,maxRecipients=32;
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
const eq=(a:unknown,b:unknown)=>JSON.stringify(a)===JSON.stringify(b);
export type Revision={workspace:string,key:{dataset:string,id:string},actor:string,seq:number,epoch:number,parents:string[]|null,deleted:boolean,blob_sha:string};
export type Recipient={node:string,recoveryFingerprint:string,grantEpoch:number,envelopeSHA256:string,envelopeBytes:number};
export type LogicalPublication={graphId:string,revision:Revision,revisionId:string,cipherBytes:number,recipients:Recipient[]};
export type DeliveryReceipt={body:string,signature:string};
type Delivery={cursor:number,publication:LogicalPublication,recipient:Recipient,receipt:DeliveryReceipt};
export type DeliveryView={cursor:number,graphId:string,revision:Revision,revisionId:string,manifestSHA256:string,cipherBytes:number,recipient:Recipient,receipt:DeliveryReceipt};
export type Blob={kind:'content'|'envelope',object:string,bytes:number,sha256:string};
export type StorageProof=Blob&{verified:true};
export interface LogicalDeps {
 store:Store; workspace:string; graphId:string;
 authenticate:(actor:string,intent:string,proof:unknown)=>Promise<boolean>;
 // Must check current live enrolled actor AND recipient, approved stable
 // mapping and exact field policy, grant epoch/recovery fingerprint and graph.
 authorize:(publication:LogicalPublication,recipient:Recipient,operation:'publish'|'read')=>Promise<boolean>;
 storeBlob:(blob:Blob,lease:string,body:Uint8Array)=>Promise<StorageProof>;
 readBlob:(blob:Blob,lease:string)=>Promise<Uint8Array>;
 sign:(body:string)=>Promise<string>;
 verifySignature:(body:string,signature:string)=>Promise<boolean>;
 // Optional private issuer; cannot be called from machine/owner HTTP.
 remoteApplyPermit?:(workspace:string,node:string,cursor:number,attestation?:MappingAttestation)=>Promise<SignedApplyPermit>;
 now?:()=>number;
}
type RecordRow={manifestSHA256:string,publication:LogicalPublication,deliveries?:Delivery[]};
type Lease={manifestSHA256:string,actor:string,recipient:Recipient,blob:Blob,operation:'publish'|'read',expiresAt:number};
const eventKey=(r:string)=>'logical:event:'+r;
const actorKey=(r:Revision)=>'logical:actor:'+JSON.stringify([r.key.dataset,r.key.id,r.actor,r.seq]);
const cursorKey=(r:string)=>'logical:cursor:'+r;
const headsKey=(r:Revision)=>'logical:heads:'+JSON.stringify([r.key.dataset,r.key.id]);
const inboxKey=(r:string,c:number)=>'logical:inbox:'+r+':'+String(c).padStart(12,'0');
const leaseKey=(l:string)=>'logical:lease:'+l;
const disabledKey=(node:string)=>'logical:revoked:'+node;
function identifier(v:unknown):v is string{return typeof v==='string'&&id.test(v)}
function digest(v:unknown):v is string{return typeof v==='string'&&hash.test(v)}
function positive(v:unknown):v is number{return typeof v==='number'&&Number.isSafeInteger(v)&&v>0}
function fields(v:unknown,keys:string[]):v is Record<string,unknown>{return !!v&&typeof v==='object'&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k))}
function parseRevision(v:unknown):Revision{
 if(!fields(v,['workspace','key','actor','seq','epoch','parents','deleted','blob_sha'])||!fields(v.key,['dataset','id'])||!identifier(v.workspace)||!identifier(v.key.id)||!identifier(v.actor)||!positive(v.seq)||!positive(v.epoch)||typeof v.deleted!=='boolean'||!['connector','connector-account','connector-setting','connector-definition','shared-setting'].includes(String(v.key.dataset)))throw deny();
 const p=v.parents;if(p!==null&&(!Array.isArray(p)||p.length<1||p.length>64||!p.every((x,i)=>digest(x)&&(i===0||p[i-1]<x))))throw deny();
 if(v.deleted?v.blob_sha!=='':!digest(v.blob_sha))throw deny();
 return {workspace:v.workspace,key:{dataset:String(v.key.dataset),id:v.key.id},actor:v.actor,seq:v.seq,epoch:v.epoch,parents:p as string[]|null,deleted:v.deleted,blob_sha:v.blob_sha as string};
}
function parseRecipient(v:unknown,deleted:boolean):Recipient{
 if(!fields(v,['node','recoveryFingerprint','grantEpoch','envelopeSHA256','envelopeBytes'])||!identifier(v.node)||!digest(v.recoveryFingerprint)||!positive(v.grantEpoch)||(deleted?(v.envelopeSHA256!==''||v.envelopeBytes!==0):(!digest(v.envelopeSHA256)||!positive(v.envelopeBytes)||Number(v.envelopeBytes)>maxWrap)))throw deny();
 return {node:v.node,recoveryFingerprint:v.recoveryFingerprint,grantEpoch:v.grantEpoch,envelopeSHA256:v.envelopeSHA256 as string,envelopeBytes:Number(v.envelopeBytes)};
}
export async function parsePublication(raw:string,workspace:string,graphId:string):Promise<LogicalPublication>{
 if(typeof raw!=='string'||enc.encode(raw).length>32768)throw deny();const v=JSON.parse(raw);
 if(!fields(v,['graphId','revision','revisionId','cipherBytes','recipients'])||v.graphId!==graphId||!digest(graphId)||!digest(v.revisionId)||!Array.isArray(v.recipients)||!v.recipients.length||v.recipients.length>maxRecipients)throw deny();
 const r=parseRevision(v.revision);if(r.workspace!==workspace||v.revisionId!==await sha(enc.encode('wick/logical-revision/v1\0'+JSON.stringify(r)))||(r.deleted?v.cipherBytes!==0:(!positive(v.cipherBytes)||Number(v.cipherBytes)>(r.key.dataset==="connector-definition"?32768:maxBody))))throw deny();
 const recipients=v.recipients.map(x=>parseRecipient(x,r.deleted));if(recipients.some((x,i)=>i>0&&recipients[i-1].node>=x.node))throw deny();
 const p={graphId,revision:r,revisionId:v.revisionId,cipherBytes:Number(v.cipherBytes),recipients};if(JSON.stringify(p)!==raw)throw deny();return p;
}
function content(p:LogicalPublication):Blob{return {kind:'content',object:'logical/v1/'+p.graphId+'/'+p.revisionId+'/content',bytes:p.cipherBytes,sha256:p.revision.blob_sha}}
function envelope(p:LogicalPublication,r:Recipient):Blob{return {kind:'envelope',object:'logical/v1/'+p.graphId+'/'+p.revisionId+'/recipient/'+r.node,bytes:r.envelopeBytes,sha256:r.envelopeSHA256}}
function proofIntent(action:string,workspace:string,actor:string,reference:string){return JSON.stringify({action,workspace,actor_node:actor,reference})}
function validCursor(n:unknown):n is number{return typeof n==='number'&&Number.isSafeInteger(n)&&n>=0&&n<=maxEvents}
export function createLogicalSync(d:LogicalDeps){
 const now=d.now??Date.now;
 function active(tx:Store,p:LogicalPublication,r:Recipient){if(tx.get(disabledKey(p.revision.actor))||tx.get(disabledKey(r.node)))throw deny();}
 async function authorized(p:LogicalPublication,r:Recipient,operation:'publish'|'read'){if(await d.authorize(p,r,operation)!==true)throw deny();d.store.atomic(tx=>active(tx,p,r));}
 async function auth(actor:string,action:string,reference:string,proof:unknown){if(!identifier(actor)||await d.authenticate(actor,proofIntent(action,d.workspace,actor,reference),proof)!==true||d.store.get(disabledKey(actor)))throw deny();}
 // Permanent local fence; owner revocation fanout must call this before
 // revocation is acknowledged. Not exposed to Gate browser or device RPC.
 function revoke(node:string){if(!identifier(node))throw deny();d.store.atomic(tx=>tx.put(disabledKey(node),true));}
 function ancestry(tx:Store,roots:string[],target:string){const todo=[...roots],seen=new Set<string>();while(todo.length){const i=todo.pop()!;if(i===target)return true;if(seen.has(i))continue;seen.add(i);const row=tx.get<RecordRow>(eventKey(i));if(!row?.deliveries)throw deny();todo.push(...(row.publication.revision.parents??[]));}return false;}
 // Store only committed global causal heads, not a recipient's local inbox
 // view. Historical committed rows from pre-index versions are reconstructed
 // once per stable record within the bounded transaction. Reservations,
 // partial R2 uploads and lost signatures cannot change the head.
 function heads(tx:Store,r:Revision):string[]{
  const k=headsKey(r),stored=tx.get<string[]>(k);
  if(stored!==undefined){if(!Array.isArray(stored)||stored.length>maxEvents||!stored.every(digest)||new Set(stored).size!==stored.length)throw deny();return stored;}
  const all=tx.list<RecordRow>('logical:event:',maxEvents+1);if(all.length>maxEvents)throw deny();
  const current=new Set<string>(),parents=new Set<string>();
  for(const [,row] of all){if(!row.deliveries||!eq(row.publication.revision.key,r.key))continue;current.add(row.publication.revisionId);for(const p of row.publication.revision.parents??[])parents.add(p);}
  const result=[...current].filter(x=>!parents.has(x)).sort();tx.put(k,result);return result;
 }
 function isSoleHead(tx:Store,e:Delivery){
  active(tx,e.publication,e.recipient);
  const row=tx.get<RecordRow>(eventKey(e.publication.revisionId)),h=heads(tx,e.publication.revision);
  return !e.publication.revision.deleted&&h.length===1&&h[0]===e.publication.revisionId&&!!row?.deliveries?.some(x=>eq(x,e));
 }
 function reserve(p:LogicalPublication,m:string){return d.store.atomic(tx=>{
  p.recipients.forEach(r=>active(tx,p,r));const prior=tx.get<RecordRow>(eventKey(p.revisionId));if(prior){if(prior.manifestSHA256!==m||!eq(prior.publication,p))throw deny();return prior.deliveries??null;}
  const r=p.revision,seq=tx.get<string>(actorKey(r));if(seq&&seq!==p.revisionId)throw deny();if((tx.get<number>('logical:count')??0)>=maxEvents)throw deny();
  for(const parent of r.parents??[]){const row=tx.get<RecordRow>(eventKey(parent));if(!row?.deliveries||!eq(row.publication.revision.key,r.key)||row.publication.revision.epoch>r.epoch||p.recipients.some(recipient=>!row.deliveries!.some(delivery=>delivery.recipient.node===recipient.node&&delivery.recipient.recoveryFingerprint===recipient.recoveryFingerprint)))throw deny();}
  if(r.seq>1){const prev=tx.get<string>(actorKey({...r,seq:r.seq-1}));if(!prev||!ancestry(tx,r.parents??[],prev))throw deny();}
  tx.put(actorKey(r),p.revisionId);tx.put(eventKey(p.revisionId),{manifestSHA256:m,publication:p} satisfies RecordRow);tx.put('logical:count',(tx.get<number>('logical:count')??0)+1);return null;
 });}
 async function makeLease(p:LogicalPublication,m:string,r:Recipient,blob:Blob,operation:'publish'|'read',actor:string){await authorized(p,r,operation);const lease=crypto.randomUUID();d.store.atomic(tx=>{active(tx,p,r);const leases=tx.list<Lease>('logical:lease:',257);for(const [k,v] of leases)if(v.expiresAt<=now())tx.remove(k);if(tx.list('logical:lease:',257).length>=256)throw deny();tx.put(leaseKey(lease),{manifestSHA256:m,actor,recipient:r,blob,operation,expiresAt:now()+30_000} satisfies Lease)});return lease;}
 async function authorizeLease(lease:string,blob:Blob,operation:'publish'|'read',revisionId:string){const l=d.store.get<Lease>(leaseKey(lease));const row=d.store.get<RecordRow>(eventKey(revisionId));if(!l||!row||l.expiresAt<=now()||l.operation!==operation||!eq(l.blob,blob)||l.manifestSHA256!==row.manifestSHA256||(operation==='read'&&!row.deliveries))throw deny();await authorized(row.publication,l.recipient,operation);d.store.atomic(tx=>{active(tx,row.publication,l.recipient);const current=tx.get<Lease>(leaseKey(lease));if(!eq(current,l)||l.expiresAt<=now())throw deny();});return true;}
 async function put(p:LogicalPublication,m:string,r:Recipient,b:Blob,body:Uint8Array){const lease=await makeLease(p,m,r,b,'publish',p.revision.actor);try{const result=await d.storeBlob(b,lease,body);if(!eq(result,{...b,verified:true}))throw deny();await authorizeLease(lease,b,'publish',p.revisionId);}finally{d.store.remove(leaseKey(lease));}}
 async function publish(raw:string,body:Uint8Array,wraps:Uint8Array[],credential:unknown):Promise<Delivery[]> {
  const p=await parsePublication(raw,d.workspace,d.graphId),m=await sha(enc.encode(raw));await auth(p.revision.actor,'logical_publish',m,credential);
  if(!(body instanceof Uint8Array)||body.byteLength!==p.cipherBytes||!Array.isArray(wraps)||wraps.length!==p.recipients.length)throw deny();const blob=body.slice(),envelopes=wraps.map(x=>{if(!(x instanceof Uint8Array)||x.byteLength>maxWrap)throw deny();return x.slice();});
  if(!p.revision.deleted&&await sha(blob)!==p.revision.blob_sha)throw deny();for(let i=0;i<p.recipients.length;i++){const r=p.recipients[i];if(envelopes[i].length!==r.envelopeBytes||(!p.revision.deleted&&await sha(envelopes[i])!==r.envelopeSHA256))throw deny();await authorized(p,r,'publish');}
  const prior=reserve(p,m);if(prior)return prior;
  if(!p.revision.deleted){await put(p,m,p.recipients[0],content(p),blob);for(let i=0;i<p.recipients.length;i++)await put(p,m,p.recipients[i],envelope(p,p.recipients[i]),envelopes[i]);}
  // Snapshot current inbox counters; async signing cannot advance them.
  const candidate=d.store.atomic(tx=>p.recipients.map(r=>{active(tx,p,r);return (tx.get<number>(cursorKey(r.node))??0)+1}));
  const result:Delivery[]=[];for(let i=0;i<p.recipients.length;i++){const r=p.recipients[i];await authorized(p,r,'publish');const receiptBody=JSON.stringify(['wick-logical-delivery-v1',m,p.revisionId,p.graphId,p.revision.workspace,p.revision.actor,r.node,r.recoveryFingerprint,r.grantEpoch,r.envelopeSHA256,p.revision.blob_sha,p.cipherBytes,r.envelopeBytes,candidate[i]]);const signature=await d.sign(receiptBody);if(typeof signature!=='string'||signature.length>1024||!signature||await d.verifySignature(receiptBody,signature)!==true)throw deny();result.push({cursor:candidate[i],publication:p,recipient:r,receipt:{body:receiptBody,signature}});}
  for(const r of p.recipients)await authorized(p,r,'publish');
  return d.store.atomic(tx=>{const row=tx.get<RecordRow>(eventKey(p.revisionId));if(!row||row.manifestSHA256!==m)throw deny();for(const r of p.recipients)active(tx,p,r);if(row.deliveries)return row.deliveries;for(const e of result){if(!validCursor(e.cursor)||(tx.get<number>(cursorKey(e.recipient.node))??0)+1!==e.cursor)throw deny();}const h=heads(tx,p.revision);const next=[...h.filter(x=>!(p.revision.parents??[]).includes(x)),p.revisionId].sort();if(next.length>maxEvents)throw deny();tx.put(headsKey(p.revision),next);for(const e of result){tx.put(cursorKey(e.recipient.node),e.cursor);tx.put(inboxKey(e.recipient.node,e.cursor),e);}tx.put(eventKey(p.revisionId),{...row,deliveries:result});return result;});
 }
 async function pull(actor:string,after:number,credential:unknown):Promise<DeliveryView|null>{if(!validCursor(after))throw deny();await auth(actor,'logical_pull',String(after),credential);const e=d.store.get<Delivery>(inboxKey(actor,after+1));if(!e){const last=d.store.get<number>(cursorKey(actor))??0;if(after!==last)throw deny();return null;}await authorized(e.publication,e.recipient,'read');const p=e.publication;return {cursor:e.cursor,graphId:p.graphId,revision:p.revision,revisionId:p.revisionId,manifestSHA256:await sha(enc.encode(JSON.stringify(p))),cipherBytes:p.cipherBytes,recipient:e.recipient,receipt:e.receipt};}
 async function download(actor:string,cursor:number,credential:unknown,requestPermit=false,attestationRaw?:string){if(!validCursor(cursor)||cursor===0)throw deny();let attestation:MappingAttestation|undefined;
  if(attestationRaw!==undefined){if(!requestPermit||typeof attestationRaw!=='string'||enc.encode(attestationRaw).length>8192)throw deny();attestation=JSON.parse(attestationRaw);}
  await auth(actor,'logical_download',String(cursor)+(requestPermit?':apply':'')+(attestationRaw!==undefined?':'+await sha(enc.encode(attestationRaw)):''),credential);const e=d.store.get<Delivery>(inboxKey(actor,cursor));if(!e||e.recipient.node!==actor)throw deny();const p=e.publication,r=e.recipient;await authorized(p,r,'read');if(p.revision.deleted)return {content:new Uint8Array(),envelope:new Uint8Array()};const m=await sha(enc.encode(JSON.stringify(p)));const read=async(b:Blob)=>{const l=await makeLease(p,m,r,b,'read',actor);try{const data=await d.readBlob(b,l);if(!(data instanceof Uint8Array)||data.length!==b.bytes||await sha(data)!==b.sha256)throw deny();await authorizeLease(l,b,'read',p.revisionId);return data;}finally{d.store.remove(leaseKey(l));}};const [c,w]=await Promise.all([read(content(p)),read(envelope(p,r))]);await authorized(p,r,'read');let remotePermit:SignedApplyPermit|undefined;
  // Only the already proof-authenticated recipient requesting this exact
  // committed cursor may receive a current-head assertion. Historical or
  // conflicted events remain downloadable for detached replay, without a permit.
  if(requestPermit&&d.remoteApplyPermit&&d.store.atomic(tx=>isSoleHead(tx,e))){
   try{const permit=await d.remoteApplyPermit(d.workspace,actor,cursor,attestation);if(permit?.permit?.node===actor&&permit.permit.revisionId===p.revisionId&&d.store.atomic(tx=>isSoleHead(tx,e)))remotePermit=permit;}catch{/* unavailable mapping/permit: detached replay only */}
  }
  await authorized(p,r,'read');return remotePermit?{content:c,envelope:w,remotePermit}:{content:c,envelope:w};}
 // Private permit authority only. This is neither an owner-browser route nor
 // a machine endpoint. It never accepts a plugin's assertion of causality.
 async function currentApply(workspace:string,node:string,cursor:number):Promise<DeliveryView|null>{
  if(workspace!==d.workspace||!identifier(node)||!validCursor(cursor)||cursor===0)throw deny();
  const e=d.store.get<Delivery>(inboxKey(node,cursor));if(!e||e.recipient.node!==node)throw deny();
  const p=e.publication;await authorized(p,e.recipient,'read');
  if(!d.store.atomic(tx=>isSoleHead(tx,e)))return null;
  if(await d.verifySignature(e.receipt.body,e.receipt.signature)!==true)throw deny();
  const m=await sha(enc.encode(JSON.stringify(p)));
  await authorized(p,e.recipient,'read');
  return d.store.atomic(tx=>isSoleHead(tx,e)?{cursor:e.cursor,graphId:p.graphId,revision:p.revision,revisionId:p.revisionId,manifestSHA256:m,cipherBytes:p.cipherBytes,recipient:e.recipient,receipt:e.receipt}:null);
 }
 // Private metadata-only current head view, restricted to the exact
 // independently approved pair/scope by the mapping authority. No object
 // paths, values, recipient keys or storage operations are returned.
 function currentMatchHeads(s:MatchScope):CurrentMatchHead[]{
  if(!s||s.workspace!==d.workspace||s.graphId!==d.graphId||!identifier(s.source)||!identifier(s.recipient)||s.source===s.recipient||!positive(s.epoch)||!digest(s.mappingDigest)||!Array.isArray(s.records)||!s.records.length||s.records.length>1024)throw deny();
  const seen=new Set<string>();
  return d.store.atomic(tx=>{
   if(tx.get(disabledKey(s.source))||tx.get(disabledKey(s.recipient)))throw deny();
   return s.records.map(key=>{
    if(!fields(key,['dataset','id'])||!identifier(key.id)||!['connector','connector-account','connector-setting','connector-definition','shared-setting'].includes(key.dataset))throw deny();
    const k=JSON.stringify(key);if(seen.has(k))throw deny();seen.add(k);
    // Only the key is needed by heads(); it never derives actor/seq from
    // this typed lookup. Recheck each actual committed publication below.
    const h=heads(tx,{key} as Revision);
    for(const revision of h){
     const row=tx.get<RecordRow>(eventKey(revision)),p=row?.publication;
     if(!row?.deliveries||!p||p.graphId!==s.graphId||p.revision.workspace!==s.workspace||p.revision.epoch!==s.epoch||!eq(p.revision.key,key)||p.recipients.length!==2||!p.recipients.some(r=>r.node===s.source)||!p.recipients.some(r=>r.node===s.recipient))throw deny();
    }
    return {key,revisions:h.slice().sort()};
   });
  });
 }
 return {publish,pull,download,revoke,authorizeLease,currentApply,currentMatchHeads};
}
