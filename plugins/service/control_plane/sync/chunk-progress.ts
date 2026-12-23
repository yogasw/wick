// Private coordinator state machine. The only caller is trusted Worker RPC;
// authentication, policy administration, storage evidence and signing are
// separate capabilities. No public routes or fallback to v3 receipts.
import {CHUNK_BYTES,CHUNK_AGGREGATE_LIMIT,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
import {STREAM_FORMAT} from "./stream-multipart.ts";
import type {Store} from "../worker/src/types.ts";

const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[0-9a-f]{64}$/u;
const deny=()=>Error("chunk_progress_not_authorized");
const enc=new TextEncoder();
const sha=async (text:string)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",enc.encode(text))),b=>b.toString(16).padStart(2,"0")).join("");
type Manifest={format:string,workspace:string,sender:string,receiver:string,dataset:string,snapshotId:string,keyId:string,keyEpoch:number,generation:number,plainBytes:number,cipherBytes:number,cipherSHA256:string,chunkSHA256s:string[]};
type Policy={workspace:string,sender:string,receiver:string,dataset:string,keyId:string,keyEpoch:number};
type Phase="stage"|"promote"|"verify";
type Row={manifest:Manifest,epoch:number,progress:number[],receipt?:Receipt};
type Rule={policy:Policy,epoch:number,enabled:boolean};
type Receipt={claims:(string|number)[],signature:string};
const key=(p:Policy)=>JSON.stringify([p.workspace,p.dataset,p.sender,p.receiver]);
const ruleKey=(p:Policy)=>"chunk:rule:"+key(p);
const headKey=(p:Policy)=>"chunk:head:"+key(p);
const pendingKey=(p:Policy)=>"chunk:pending:"+key(p);
const manifestKey=(digest:string)=>"chunk:manifest:"+digest;
function policyOf(m:Manifest):Policy {
  const {workspace,sender,receiver,dataset,keyId,keyEpoch}=m;
  return {workspace,sender,receiver,dataset,keyId,keyEpoch};
}
function validPolicy(p:Policy){
  return p&&[p.workspace,p.sender,p.receiver,p.dataset,p.keyId].every(x=>typeof x==="string"&&id.test(x))&&Number.isSafeInteger(p.keyEpoch)&&p.keyEpoch>0&&p.keyEpoch<=0xffffffff;
}
export function parseManifest(raw:string):Manifest {
  if(typeof raw!=="string"||raw.length>CHUNK_MANIFEST_LIMIT||enc.encode(raw).byteLength>CHUNK_MANIFEST_LIMIT) throw deny();
  const m=JSON.parse(raw);
  const {format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s}=m;
  const canonical={format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s};
  if(JSON.stringify(canonical)!==raw||format!==STREAM_FORMAT||!validPolicy(canonical)||typeof snapshotId!=="string"||!id.test(snapshotId)||
     ![generation,plainBytes,cipherBytes].every(x=>Number.isSafeInteger(x)&&x>0)||cipherBytes<=plainBytes||
     cipherBytes>CHUNK_AGGREGATE_LIMIT||cipherBytes>plainBytes+Math.floor(plainBytes/50)+1024||
     typeof cipherSHA256!=="string"||!hash.test(cipherSHA256)||!Array.isArray(chunkSHA256s)||
     chunkSHA256s.length!==Math.ceil(cipherBytes/CHUNK_BYTES)||!chunkSHA256s.every(x=>typeof x==="string"&&hash.test(x)))throw deny();
  return canonical;
}
export interface ProgressDeps {
  store:Store;
  // Public node authentication must occur at the enrolled identity service,
  // consuming a fresh exact operation proof; no bearer is stored here.
  authenticate:(workspace:string,sender:string,intent:string,credential:unknown)=>Promise<boolean>;
  live:(workspace:string,node:string)=>Promise<boolean>;
  // Storage worker alone holds buckets and independently checks this
  // coordinator's lease before and after each storage operation.
  transfer:(phase:Phase,entry:Readonly<Record<string,unknown>>,lease:string,body?:Uint8Array)=>Promise<unknown>;
  sign:(claims:readonly (string|number)[])=>Promise<string>;
  now?:()=>number;
}
export function createChunkProgress({store,authenticate,live,transfer,sign,now=Date.now}:ProgressDeps) {
  function requireRule(tx:Store,m:Manifest,epoch?:number) {
    const p=policyOf(m),r=tx.get<Rule>(ruleKey(p));
    if(!r?.enabled||JSON.stringify(r.policy)!==JSON.stringify(p)||(epoch!==undefined&&r.epoch!==epoch))throw deny();
    return r;
  }
  function setRule(p:Policy,enabled:boolean) {
    if(!validPolicy(p)||typeof enabled!=="boolean")throw deny();
    // Separate trusted management capability. A policy change permanently
    // fences any previously reserved manifest, including after reenabling.
    const canonical={workspace:p.workspace,sender:p.sender,receiver:p.receiver,dataset:p.dataset,keyId:p.keyId,keyEpoch:p.keyEpoch};
    return store.atomic(tx=>{
      const prior=tx.get<Rule>(ruleKey(canonical));
      if(prior&&canonical.keyEpoch<prior.policy.keyEpoch)throw deny();
      const epoch=(prior?.epoch??0)+1;
      tx.put(ruleKey(canonical),{policy:canonical,enabled,epoch});
      return epoch;
    });
  }
  async function checkLive(m:Manifest) {
    if(await live(m.workspace,m.sender)!==true||await live(m.workspace,m.receiver)!==true)throw deny();
  }
  async function proof(m:Manifest,intent:{action:string,manifestSHA256:string,index?:number,chunkSHA256?:string},credential:unknown) {
    const canonical={action:intent.action,workspace:m.workspace,actor_node:m.sender,manifestSHA256:intent.manifestSHA256,
      ...(intent.index===undefined?{}:{index:intent.index,chunkSHA256:intent.chunkSHA256})};
    if(await authenticate(m.workspace,m.sender,JSON.stringify(canonical),credential)!==true)throw deny();
    await checkLive(m);
  }
  function row(digest:string) {
    if(typeof digest!=="string"||!hash.test(digest))throw deny();
    const r=store.get<Row>(manifestKey(digest));if(!r)throw deny();return r;
  }
  async function begin(raw:string,digest:string,credential:unknown) {
    const m=parseManifest(raw);
    if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"begin",manifestSHA256:digest},credential);
    return store.atomic(tx=>{
      const r=requireRule(tx,m);
      const prior=tx.get<Row>(manifestKey(digest));
      if(prior){if(prior.epoch!==r.epoch)throw deny();return {manifestSHA256:digest};}
      const generation=tx.get<number>(headKey(m))??0;
      if(m.generation!==generation+1)throw deny();
      const pending=tx.get<{digest:string,epoch:number}>(pendingKey(m));
      if(pending?.epoch===r.epoch&&pending.digest!==digest)throw deny();
      tx.put(pendingKey(m),{digest,epoch:r.epoch});
      tx.put(manifestKey(digest),{manifest:m,epoch:r.epoch,progress:m.chunkSHA256s.map(()=>0)});
      return {manifestSHA256:digest};
    });
  }
  const ranks={stage:1,promote:2,verify:3};
  function entry(m:Manifest,digest:string,index:number) {
    const {chunkSHA256s,...scope}=m;
    if(!Number.isInteger(index)||index<0||index>=chunkSHA256s.length)throw deny();
    return {...scope,manifestSHA256:digest,index,chunkSHA256:chunkSHA256s[index]};
  }
  async function authorizeLease(lease:string,submitted:any,phase:Phase) {
    const l=store.get<{digest:string,index:number,phase:Phase,expires:number}>("chunk:lease:"+lease);
    if(!l||l.expires<=now()||l.phase!==phase)throw deny();
    const r=row(l.digest);
    requireRule(store,r.manifest,r.epoch);
    if(r.receipt||r.progress[l.index]<ranks[l.phase]-1||
        (store.get<number>(headKey(r.manifest))??0)!==r.manifest.generation-1)throw deny();
    await checkLive(r.manifest);
    const current=row(l.digest);
    requireRule(store,current.manifest,current.epoch);
    if(l.expires<=now()||!store.get("chunk:lease:"+lease)||current.receipt||
      (store.get<number>(headKey(current.manifest))??0)!==current.manifest.generation-1)throw deny();
    const trusted=entry(r.manifest,l.digest,l.index);
    if(!Object.entries(trusted).every(([k,v])=>submitted?.[k]===v))throw deny();
    return trusted;
  }
  async function operation(phase:Phase,digest:string,index:number,chunkSHA256:string,credential:unknown,body?:Uint8Array) {
    if(!Object.hasOwn(ranks,phase))throw deny();
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:phase,manifestSHA256:digest,index,chunkSHA256},credential);
    const rank=ranks[phase],lease=crypto.randomUUID();
    const skip=store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      requireRule(tx,current.manifest,current.epoch);
      if(current.progress[index]>=rank)return true;
      if(current.progress[index]!==rank-1||current.receipt||(tx.get<number>(headKey(current.manifest))??0)!==current.manifest.generation-1)throw deny();
      const leases=tx.list<{expires:number}>("chunk:lease:",1024);
      let active=0;
      for(const [key,record] of leases){
        if(record.expires<=now())tx.remove(key);else active++;
      }
      // Keep retry storms bounded; no provider access before this transaction.
      if(active>=128||leases.length>=1024)throw deny();
      tx.put("chunk:lease:"+lease,{digest,index,phase,expires:now()+30000});
      return false;
    });
    if(skip)return {manifestSHA256:digest,index,phase,completed:true};
    try{
      const result:any=await transfer(phase,e,lease,body);
      if(result?.scope?.index!==index||result.scope.manifestSHA256!==digest||result.scope.chunkSHA256!==chunkSHA256||
         (phase==="verify"&&result.verified!==true))throw deny();
      await authorizeLease(lease,e,phase);
      return store.atomic(tx=>{
        const current=tx.get<Row>(manifestKey(digest))!;requireRule(tx,current.manifest,current.epoch);
        if(current.receipt||(tx.get<number>(headKey(current.manifest))??0)!==current.manifest.generation-1)throw deny();
        current.progress[index]=Math.max(current.progress[index],rank);
        tx.put(manifestKey(digest),current);return {manifestSHA256:digest,index,phase,completed:true};
      });
    }finally{store.remove("chunk:lease:"+lease);}
  }
  async function status(digest:string,index:number,chunkSHA256:string,credential:unknown) {
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:"status",manifestSHA256:digest,index,chunkSHA256},credential);
    const current=row(digest);requireRule(store,current.manifest,current.epoch);
    return {phase:current.progress[index]};
  }
  async function commit(digest:string,credential:unknown) {
    const r=row(digest),m=r.manifest;
    await proof(m,{action:"commit",manifestSHA256:digest},credential);
    requireRule(store,m,r.epoch);
    if(r.receipt){if(Number(r.receipt.claims[15])<=Math.floor(now()/1000))throw deny();return r.receipt;}
    if(r.progress.some(x=>x!==3)||(store.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
    const issued=Math.floor(now()/1000),claims=["wick-chunk-receipt-v1",digest,m.workspace,m.dataset,m.sender,m.receiver,m.snapshotId,m.keyId,m.keyEpoch,m.generation,m.generation-1,m.plainBytes,m.cipherBytes,m.cipherSHA256,issued,issued+900];
    const signature=await sign(claims);
    if(typeof signature!=="string"||!/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(signature))throw deny();
    await checkLive(m);
    return store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;requireRule(tx,m,r.epoch);
      if(current.receipt){if(Number(current.receipt.claims[15])<=Math.floor(now()/1000))throw deny();return current.receipt;}
      if(current.progress.some(x=>x!==3)||(tx.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
      const receipt={claims,signature};current.receipt=receipt;tx.put(manifestKey(digest),current);tx.put(headKey(m),m.generation);tx.remove(pendingKey(m));return receipt;
    });
  }
  async function receipt(raw:string,digest:string,credential:unknown){
    const m=parseManifest(raw);if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"receipt",manifestSHA256:digest},credential);
    const r=store.get<Row>(manifestKey(digest));requireRule(store,m,r?.epoch);
    if(r?.receipt&&Number(r.receipt.claims[15])<=Math.floor(now()/1000))throw deny();
    if(!r&&(store.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
    return r?.receipt??null;
  }
  return {setRule,begin,status,operation,authorizeLease,commit,receipt};
}
