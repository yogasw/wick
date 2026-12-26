// Private coordinator state machine. The only caller is trusted Worker RPC;
// authentication, policy administration, storage evidence and signing are
// separate capabilities. No public routes or fallback to v3 receipts.
import type {PhysicalDeltaPolicy} from "./physical-delta-policy.ts";
import type {BackupProgress} from "./backup-progress.ts";
import {CHUNK_BYTES,CHUNK_AGGREGATE_LIMIT,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
import {STREAM_FORMAT} from "./stream-multipart.ts";
import type {Store} from "../worker/src/types.ts";
import {parseEnvelopeScope,WORKSPACE_RECOVERY_RECIPIENT} from "./key-envelope-registry.ts";
import type {EnvelopeScope} from "./key-envelope-registry.ts";
import {parseChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {ChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {JoinRestoreAccess,JoinRestoreProof} from "./join-r2-restore-policy.ts";

const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[0-9a-f]{64}$/u;
const deny=()=>Error("chunk_progress_not_authorized");
const enc=new TextEncoder();
const sha=async (text:string)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",enc.encode(text))),b=>b.toString(16).padStart(2,"0")).join("");
type Manifest={format:string,workspace:string,sender:string,receiver:string,dataset:string,snapshotId:string,keyId:string,keyEpoch:number,generation:number,plainBytes:number,cipherBytes:number,cipherSHA256:string,chunkSHA256s:string[],graphId?:string,policyEpoch?:number};
type Policy={workspace:string,sender:string,receiver:string,dataset:string,keyId:string,keyEpoch:number};
type Phase="stage"|"promote"|"verify";
type LeasePhase=Phase|"read";
type Lease={digest:string,index:number,phase:LeasePhase,expires:number,join?:JoinRestoreAccess};
type EnvelopeQuery=Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">;
type Row={manifest:Manifest,epoch:number,envelope:EnvelopeScope,progress:number[],receipt?:Receipt,historicalReceipt?:Receipt,startedAt?:number,updatedAt?:number};
type Rule={policy:Policy,epoch:number,enabled:boolean};
type Receipt={claims:(string|number)[],signature:string};
const key=(p:Policy)=>JSON.stringify([p.workspace,p.dataset,p.sender,p.receiver]);
const ruleKey=(p:Policy)=>"chunk:rule:"+key(p);
const headKey=(p:Policy)=>"chunk:head:"+key(p);
const pendingKey=(p:Policy)=>"chunk:pending:"+key(p);
const manifestKey=(digest:string)=>"chunk:manifest:"+digest;
const verifiedHeadKey=(p:Policy)=>"chunk:verified-head:"+key(p);
type VerifiedHead={digest:string,graphId:string};
// Unique operator-provisioned identity for a single approved production graph.
// Never reuse on an isolated/dev graph; no default or name heuristic.
export function productionGraphId(mode:unknown,value:unknown):string|null {
  return mode==="production"&&typeof value==="string"&&/^[0-9a-f]{64}$/u.test(value)?value:null;
}
function policyOf(m:Policy):Policy {
  const {workspace,sender,receiver,dataset,keyId,keyEpoch}=m;
  return {workspace,sender,receiver,dataset,keyId,keyEpoch};
}
function validPolicy(p:Policy){
  return p&&[p.workspace,p.sender,p.receiver,p.dataset,p.keyId].every(x=>typeof x==="string"&&id.test(x))&&Number.isSafeInteger(p.keyEpoch)&&p.keyEpoch>0&&p.keyEpoch<=0xffffffff;
}
export function parseManifest(raw:string):Manifest {
  if(typeof raw!=="string"||raw.length>CHUNK_MANIFEST_LIMIT||enc.encode(raw).byteLength>CHUNK_MANIFEST_LIMIT) throw deny();
  const m=JSON.parse(raw);
  const {format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s,graphId,policyEpoch}=m;
  const pinned=graphId!==undefined||policyEpoch!==undefined;
  if(pinned&&(typeof graphId!=="string"||!hash.test(graphId)||!Number.isSafeInteger(policyEpoch)||policyEpoch<1))throw deny();
  const canonical={format,workspace,sender,receiver,dataset,snapshotId,keyId,keyEpoch,generation,plainBytes,cipherBytes,cipherSHA256,chunkSHA256s,...(pinned?{graphId,policyEpoch}:{})};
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
  resolveEnvelope:(scope:EnvelopeQuery)=>Promise<EnvelopeScope|null>;
  // Optional required R2 envelope check in the reviewed graph. Deliberately
  // at baseline reservation and receipt only, never at each chunk phase.
  verifyEnvelopeReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  verifyPhysicalReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  workspaceRecoveryEnabled?:boolean;
  workspaceRecoveryRequired?:boolean;
  verifyWorkspaceReplica?:(scope:EnvelopeScope)=>Promise<boolean>;
  read?:(entry:Readonly<Record<string,unknown>>,lease:string)=>Promise<Uint8Array>;
  sign:(claims:readonly (string|number)[])=>Promise<string>;
  now?:()=>number;
  productionGraphId?:string|null;
  // Optional reviewed, private cross-device restore authority. Absent by
  // default. Does not reuse source credentials or a same-node read grant.
  joinRestore?:{
    authorize:(proof:JoinRestoreProof,credential:unknown)=>Promise<JoinRestoreAccess>;
    revalidate:(access:JoinRestoreAccess)=>Promise<boolean>;
  };
}
export function createChunkProgress({store,authenticate,live,transfer,resolveEnvelope,verifyEnvelopeReplica,verifyPhysicalReplica,workspaceRecoveryEnabled=false,workspaceRecoveryRequired=false,verifyWorkspaceReplica,read,sign,now=Date.now,productionGraphId:graphId=null,joinRestore}:ProgressDeps) {
  function requireRule(tx:Store,m:Policy & {policyEpoch?:number},epoch?:number) {
    const p=policyOf(m),r=tx.get<Rule>(ruleKey(p));
    if(!r?.enabled||JSON.stringify(r.policy)!==JSON.stringify(p)||(epoch!==undefined&&r.epoch!==epoch)||(m.policyEpoch!==undefined&&r.epoch!==m.policyEpoch))throw deny();
    return r;
  }
  function setRule(p:Policy,enabled:boolean,expectedEpoch:number) {
    if(!validPolicy(p)||typeof enabled!=="boolean")throw deny();
    // Separate trusted management capability. A policy change permanently
    // fences any previously reserved manifest, including after reenabling.
    const canonical={workspace:p.workspace,sender:p.sender,receiver:p.receiver,dataset:p.dataset,keyId:p.keyId,keyEpoch:p.keyEpoch};
    return store.atomic(tx=>{
      const prior=tx.get<Rule>(ruleKey(canonical));
      if(prior&&canonical.keyEpoch<prior.policy.keyEpoch)throw deny();
      if(!Number.isSafeInteger(expectedEpoch)||expectedEpoch<0||expectedEpoch>=Number.MAX_SAFE_INTEGER||(prior?.epoch??0)!==expectedEpoch)throw deny();
      const epoch=(prior?.epoch??0)+1;
      tx.put(ruleKey(canonical),{policy:canonical,enabled,epoch});
      return epoch;
    });
  }
  function initialApproved(p:Policy){
    if(!validPolicy(p))return false;
    const prior=store.get<Rule>(ruleKey(p));
    return prior?.enabled===true&&prior.epoch===1&&JSON.stringify(prior.policy)===JSON.stringify(policyOf(p));
  }
  function sameEnvelope(a:EnvelopeScope|undefined,b:EnvelopeScope|undefined) {
    return !!a&&!!b&&JSON.stringify(a)===JSON.stringify(b);
  }
  async function envelopeFor(m:Policy,pinned?:EnvelopeScope) {
    const query:EnvelopeQuery={purpose:"snapshot",...policyOf(m)};
    // Fail closed: no old v3 or implicit same-device backup without an
    // independently owner-pinned, committed encrypted recovery envelope.
    if(typeof resolveEnvelope!=="function")throw deny();
    const resolved=await resolveEnvelope(query);
    if(!resolved)throw deny();
    const exact=parseEnvelopeScope(resolved);
    if(!Object.entries(query).every(([k,v])=>exact[k as keyof EnvelopeScope]===v)||
      (pinned!==undefined&&!sameEnvelope(exact,pinned)))throw deny();
    return exact;
  }
  async function workspaceEnvelopeFor(m:Policy) {
    const query:EnvelopeQuery={purpose:"workspace-recovery",...policyOf(m),receiver:WORKSPACE_RECOVERY_RECIPIENT};
    if(!workspaceRecoveryEnabled||!verifyWorkspaceReplica)throw deny();
    const resolved=await resolveEnvelope(query);
    if(!resolved)throw deny();
    const exact=parseEnvelopeScope(resolved);
    if(!Object.entries(query).every(([k,v])=>exact[k as keyof EnvelopeScope]===v)||await verifyWorkspaceReplica(exact)!==true)throw deny();
    return exact;
  }
  async function pinnedEnvelope(r:Row) {
    if(!r.envelope)throw deny();
    return envelopeFor(r.manifest,r.envelope);
  }
  async function checkLive(m:Policy) {
    if(await live(m.workspace,m.sender)!==true||await live(m.workspace,m.receiver)!==true)throw deny();
  }
  async function proof(m:Manifest,intent:{action:string,manifestSHA256:string,index?:number,chunkSHA256?:string,count?:number},credential:unknown,actor=m.sender) {
    const canonical={action:intent.action,workspace:m.workspace,actor_node:actor,manifestSHA256:intent.manifestSHA256,
      ...(intent.index===undefined?{}:{index:intent.index,chunkSHA256:intent.chunkSHA256}),...(intent.count===undefined?{}:{count:intent.count})};
    if(await authenticate(m.workspace,actor,JSON.stringify(canonical),credential)!==true)throw deny();
    await checkLive(m);
  }
  function requireManifestGraph(m:Manifest){
    if(graphId!==null){if(m.graphId!==graphId||!Number.isSafeInteger(m.policyEpoch)||Number(m.policyEpoch)<1)throw deny();}
    else if(m.graphId!==undefined||m.policyEpoch!==undefined)throw deny();
    return m;
  }
  function row(digest:string) {
    if(typeof digest!=="string"||!hash.test(digest))throw deny();
    const r=store.get<Row>(manifestKey(digest));if(!r)throw deny();requireManifestGraph(r.manifest);if(r.manifest.policyEpoch!==undefined&&r.epoch!==r.manifest.policyEpoch)throw deny();return r;
  }
  async function begin(raw:string,digest:string,credential:unknown) {
    const m=requireManifestGraph(parseManifest(raw));
    if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"begin",manifestSHA256:digest},credential);
    const envelope=await envelopeFor(m);
    if(verifyEnvelopeReplica&&await verifyEnvelopeReplica(envelope)!==true)throw deny();
    if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);
    return store.atomic(tx=>{
      const r=requireRule(tx,m);
      const prior=tx.get<Row>(manifestKey(digest));
      if(prior){if(prior.epoch!==r.epoch||!sameEnvelope(prior.envelope,envelope))throw deny();return {manifestSHA256:digest,ensureProtocol:2,progress:prior.progress.join("")};}
      const generation=tx.get<number>(headKey(m))??0;
      if(m.generation!==generation+1)throw deny();
      const pending=tx.get<{digest:string,epoch:number}>(pendingKey(m));
      if(pending?.epoch===r.epoch&&pending.digest!==digest)throw deny();
      tx.put(pendingKey(m),{digest,epoch:r.epoch});
      tx.put(manifestKey(digest),{manifest:m,epoch:r.epoch,envelope,progress:m.chunkSHA256s.map(()=>0),startedAt:now(),updatedAt:now()});
      return {manifestSHA256:digest,ensureProtocol:2,progress:m.chunkSHA256s.map(()=>0).join("")};
    });
  }
  const ranks={stage:1,promote:2,verify:3};
  function entry(m:Manifest,digest:string,index:number) {
    const {chunkSHA256s,graphId: _graphId,policyEpoch: _policyEpoch,...scope}=m;
    if(!Number.isInteger(index)||index<0||index>=chunkSHA256s.length)throw deny();
    return {...scope,manifestSHA256:digest,index,chunkSHA256:chunkSHA256s[index]};
  }
  function requireCommitted(tx:Store,r:Row,digest:string,unexpired:boolean) {
    requireRule(tx,r.manifest,r.epoch);
    if(!r.receipt||r.receipt.claims[1]!==digest||r.progress.some(x=>x!==3)||
        (tx.get<number>(headKey(r.manifest))??0)!==r.manifest.generation||
        Number(r.receipt.claims[14])>Math.floor(now()/1000)||
        (unexpired&&Number(r.receipt.claims[15])<=Math.floor(now()/1000)))throw deny();
    return r.receipt;
  }
  function reserveLease(tx:Store,lease:string,digest:string,index:number,phase:LeasePhase,join?:JoinRestoreAccess){
    const leases=tx.list<{expires:number}>("chunk:lease:",1024);
    let active=0;
    for(const [key,record] of leases){
      if(record.expires<=now())tx.remove(key);else active++;
    }
    if(active>=128||leases.length>=1024)throw deny();
    if(join&&phase!=="read")throw deny();
    tx.put("chunk:lease:"+lease,{digest,index,phase,expires:now()+30000,...(join?{join}:{})});
  }
  function checkLease(lease:string,phase:LeasePhase) {
    const l=store.get<Lease>("chunk:lease:"+lease);
    if(!l||l.expires<=now()||l.phase!==phase)throw deny();
    const r=row(l.digest);
    if(!r.envelope)throw deny();
    if(phase==="read")requireCommitted(store,r,l.digest,!l.join);
    else {
      requireRule(store,r.manifest,r.epoch);
      if(r.receipt||r.progress[l.index]<ranks[phase]-1||
        (store.get<number>(headKey(r.manifest))??0)!==r.manifest.generation-1)throw deny();
    }
    return {l,r};
  }
  async function authorizeLease(lease:string,submitted:any,phase:LeasePhase) {
    const {l,r}=checkLease(lease,phase);
    if(l.join)await checkedJoin(l.join,l.digest);
    await checkLive(r.manifest);
    await pinnedEnvelope(r);
    const current=checkLease(lease,phase);
    if(!sameEnvelope(r.envelope,current.r.envelope)||JSON.stringify(l.join)!==JSON.stringify(current.l.join))throw deny();
    const trusted=entry(current.r.manifest,current.l.digest,current.l.index);
    if(!Object.entries(trusted).every(([k,v])=>submitted?.[k]===v))throw deny();
    return trusted;
  }
  async function operation(phase:Phase,digest:string,index:number,chunkSHA256:string,credential:unknown,body?:Uint8Array) {
    if(!Object.hasOwn(ranks,phase))throw deny();
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:phase,manifestSHA256:digest,index,chunkSHA256},credential);
    return applyPhase(phase,digest,index,chunkSHA256,r,e,body);
  }
  // An ensure proof authorizes only the exact immutable chunk, not arbitrary
  // storage or policy operations. Retain each phase's independent lease and
  // current policy/envelope/liveness checks, including after provider I/O.
  async function ensure(digest:string,index:number,chunkSHA256:string,credential:unknown,body:Uint8Array) {
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256||!(body instanceof Uint8Array)||
      body.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
    await proof(r.manifest,{action:"ensure",manifestSHA256:digest,index,chunkSHA256},credential);
    await verifyBodyHash(body,chunkSHA256);
    await ensurePhases(digest,index,chunkSHA256,r,e,body);
    return {manifestSHA256:digest,index,phase:"verify",completed:true};
  }
  async function verifyBodyHash(body:Uint8Array,expected:string){
    const digestBytes=await crypto.subtle.digest("SHA-256",Uint8Array.from(body));
    if(Array.from(new Uint8Array(digestBytes),b=>b.toString(16).padStart(2,"0")).join("")!==expected)throw deny();
  }
  // The range proof binds the exact ordered hash vector of 2–4 existing
  // manifest chunks. Verify every byte before any storage side effect.
  async function ensureRange(digest:string,index:number,rangeHash:string,count:number,credential:unknown,body:Uint8Array){
    const r=row(digest);
    if(!Number.isSafeInteger(index)||index<0||!Number.isSafeInteger(count)||count<2||count>4||index+count>r.manifest.chunkSHA256s.length||!(body instanceof Uint8Array))throw deny();
    const hashes=r.manifest.chunkSHA256s.slice(index,index+count);
    if(await sha(hashes.join(""))!==rangeHash)throw deny();
    const expected=Math.min(count*CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES);
    if(body.byteLength!==expected)throw deny();
    await proof(r.manifest,{action:"ensure_range",manifestSHA256:digest,index,chunkSHA256:rangeHash,count},credential);
    for(let offset=0;offset<count;offset++)await verifyBodyHash(body.subarray(offset*CHUNK_BYTES,Math.min((offset+1)*CHUNK_BYTES,expected)),hashes[offset]);
    for(let offset=0;offset<count;offset++){
      const at=index+offset;
      await ensurePhases(digest,at,hashes[offset],r,entry(r.manifest,digest,at),body.subarray(offset*CHUNK_BYTES,Math.min((offset+1)*CHUNK_BYTES,expected)));
    }
    return {manifestSHA256:digest,index,count,phase:"verify",completed:true};
  }
  async function ensurePhases(digest:string,index:number,chunkSHA256:string,r:Row,e:ReturnType<typeof entry>,body:Uint8Array){
    for(const phase of ["stage","promote","verify"] as const){
      await checkLive(r.manifest);
      await applyPhase(phase,digest,index,chunkSHA256,r,e,phase==="stage"?body:undefined);
    }
  }
  async function applyPhase(phase:Phase,digest:string,index:number,chunkSHA256:string,r:Row,e:ReturnType<typeof entry>,body?:Uint8Array) {
    await pinnedEnvelope(r);
    const rank=ranks[phase],lease=crypto.randomUUID();
    const skip=store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      requireRule(tx,current.manifest,current.epoch);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      if(current.progress[index]>=rank)return true;
      if(current.progress[index]!==rank-1||current.receipt||(tx.get<number>(headKey(current.manifest))??0)!==current.manifest.generation-1)throw deny();
      reserveLease(tx,lease,digest,index,phase);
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
        if(!sameEnvelope(current.envelope,r.envelope))throw deny();
        if(current.receipt||(tx.get<number>(headKey(current.manifest))??0)!==current.manifest.generation-1)throw deny();
        current.progress[index]=Math.max(current.progress[index],rank);
        current.updatedAt=now();
        tx.put(manifestKey(digest),current);return {manifestSHA256:digest,index,phase,completed:true};
      });
    }finally{store.remove("chunk:lease:"+lease);}
  }
  async function status(digest:string,index:number,chunkSHA256:string,credential:unknown) {
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:"status",manifestSHA256:digest,index,chunkSHA256},credential);
    await pinnedEnvelope(r);
    const current=row(digest);requireRule(store,current.manifest,current.epoch);
    if(!sameEnvelope(current.envelope,r.envelope))throw deny();
    return {phase:current.progress[index]};
  }
  async function commit(digest:string,credential:unknown) {
    const r=row(digest),m=r.manifest;
    await proof(m,{action:"commit",manifestSHA256:digest},credential);
    const envelope=await pinnedEnvelope(r);
    if(verifyEnvelopeReplica&&await verifyEnvelopeReplica(envelope)!==true)throw deny();
    if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);
    requireRule(store,m,r.epoch);
    if(r.receipt){if(Number(r.receipt.claims[15])<=Math.floor(now()/1000))throw deny();return r.receipt;}
    if(r.progress.some(x=>x!==3)||(store.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
    const issued=Math.floor(now()/1000),claims=["wick-chunk-receipt-v1",digest,m.workspace,m.dataset,m.sender,m.receiver,m.snapshotId,m.keyId,m.keyEpoch,m.generation,m.generation-1,m.plainBytes,m.cipherBytes,m.cipherSHA256,issued,issued+900];
    const signature=await sign(claims);
    if(typeof signature!=="string"||!/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(signature))throw deny();
    await checkLive(m);
    await pinnedEnvelope(r);
    if(verifyEnvelopeReplica&&await verifyEnvelopeReplica(envelope)!==true)throw deny();
    if(workspaceRecoveryRequired)await workspaceEnvelopeFor(m);
    return store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;requireRule(tx,m,r.epoch);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      if(current.receipt){if(Number(current.receipt.claims[15])<=Math.floor(now()/1000))throw deny();return current.receipt;}
      if(current.progress.some(x=>x!==3)||(tx.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
      const receipt={claims,signature};current.receipt=receipt;current.historicalReceipt=receipt;current.updatedAt=now();tx.put(manifestKey(digest),current);tx.put(headKey(m),m.generation);
      // Mark only an authenticated new commit made in this approved graph.
      // Do not retrofit historical, synthetic, or foreign-graph receipts.
      if(graphId&&/^[0-9a-f]{64}$/u.test(graphId))tx.put(verifiedHeadKey(m),{digest,graphId});
      else tx.remove(verifiedHeadKey(m));
      tx.remove(pendingKey(m));return receipt;
    });
  }
  async function receipt(raw:string,digest:string,credential:unknown){
    const m=requireManifestGraph(parseManifest(raw));if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"receipt",manifestSHA256:digest},credential);
    const r=store.get<Row>(manifestKey(digest));requireRule(store,m,r?.epoch);
    const envelope=r?await pinnedEnvelope(r):await envelopeFor(m);
    const current=store.get<Row>(manifestKey(digest));requireRule(store,m,current?.epoch);
    if(current&&!sameEnvelope(current.envelope,envelope))throw deny();
    if(current?.receipt&&Number(current.receipt.claims[15])<=Math.floor(now()/1000))throw deny();
    if(!current&&(store.get<number>(headKey(m))??0)!==m.generation-1)throw deny();
    return current?.receipt??null;
  }
  async function renewReceipt(raw:string,digest:string,credential:unknown) {
    const m=requireManifestGraph(parseManifest(raw));
    if(await sha(raw)!==digest)throw deny();
    await proof(m,{action:"renew_receipt",manifestSHA256:digest},credential,m.receiver);
    const r=row(digest);
    await pinnedEnvelope(r);
    const prior=requireCommitted(store,r,digest,false);
    if(JSON.stringify(r.manifest)!==raw)throw deny();
    if(Number(prior.claims[15])>Math.floor(now()/1000))return prior;
    const issued=Math.floor(now()/1000);
    // Sign exactly the already committed claims, changing times only.
    const claims=[...prior.claims.slice(0,14),issued,issued+900];
    const signature=await sign(claims);
    if(typeof signature!=="string"||!/^[A-Za-z0-9+/]{80,112}={0,2}$/u.test(signature))throw deny();
    await checkLive(m);
    await pinnedEnvelope(r);
    return store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      const receipt=requireCommitted(tx,current,digest,false);
      if(Number(receipt.claims[15])>Math.floor(now()/1000))return receipt;
      if(JSON.stringify(receipt)!==JSON.stringify(prior)||Number(receipt.claims[14])>=issued)throw deny();
      const renewed={claims,signature};current.historicalReceipt??=prior;current.receipt=renewed;tx.put(manifestKey(digest),current);
      return renewed;
    });
  }
  async function readChunk(digest:string,index:number,chunkSHA256:string,credential:unknown) {
    if(typeof read!=="function")throw deny();
    const r=row(digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==chunkSHA256)throw deny();
    await proof(r.manifest,{action:"read_chunk",manifestSHA256:digest,index,chunkSHA256},credential,r.manifest.receiver);
    await pinnedEnvelope(r);
    const lease=crypto.randomUUID();
    store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      requireCommitted(tx,current,digest,true);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      reserveLease(tx,lease,digest,index,"read");
    });
    try{
      const bytes=await read(e,lease);
      if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
      await authorizeLease(lease,e,"read");
      return bytes;
    }finally{store.remove("chunk:lease:"+lease);}
  }
  // Keep the original committed physical manifest and its historical
  // receipt intact. Fresh recipient authorization is separate; renewing the
  // original receipt would change the exact owner-approved receipt digest.
  async function checkedJoin(access:JoinRestoreAccess,digest:string){
    const i=access?.intent;
    if(!joinRestore||!i||!graphId||i.graphId!==graphId||i.manifestDigest!==digest||i.expiresAt<=now()||!hash.test(access.envelopeDigest)||i.recipientNode===i.sourceNode||await joinRestore.revalidate(access)!==true)throw deny();
    const evidence=await joinSourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
    if(evidence.manifestDigest!==digest||evidence.receiptDigest!==i.receiptDigest||evidence.generation!==i.generation||evidence.keyEpoch!==i.keyEpoch||evidence.policyEpoch!==i.policyEpoch||evidence.recoveryFingerprint!==i.sourceRecoveryFingerprint)throw deny();
    const r=row(digest);
    if(r.manifest.sender!==i.sourceNode||r.manifest.receiver!==i.sourceNode||r.manifest.workspace!==i.workspace||r.manifest.dataset!==i.dataset)throw deny();
    const receipt=requireCommitted(store,r,digest,false);
    if(await sha(JSON.stringify(receipt))!==i.receiptDigest||i.expiresAt<=now())throw deny();
    return {r,receipt};
  }
  async function joinAccess(proof:JoinRestoreProof,credential:unknown,action:"read-manifest"|"read-chunk"){
    if(!joinRestore||proof?.action!==action)throw deny();
    const access=await joinRestore.authorize(proof,credential);
    if(!access||access.intent.recipientNode!==proof.actor||access.intent.recipientNode!==proof.recipientNode||access.intent.ticketHash!==proof.ticketHash)throw deny();
    return access;
  }
  // Private metadata verifier for the Join policy; no ciphertext or lease.
  async function joinCommittedChunk(i:JoinRestoreAccess["intent"],index:number,digest:string){
    try{
      if(!i||!Number.isSafeInteger(index)||!hash.test(digest))return false;
      const e=await joinSourceEvidence(i.workspace,i.sourceNode,i.dataset,i.graphId);
      if(e.manifestDigest!==i.manifestDigest||e.receiptDigest!==i.receiptDigest||e.generation!==i.generation||e.keyEpoch!==i.keyEpoch||e.policyEpoch!==i.policyEpoch||e.recoveryFingerprint!==i.sourceRecoveryFingerprint)return false;
      const r=row(i.manifestDigest);
      return entry(r.manifest,i.manifestDigest,index).chunkSHA256===digest;
    }catch{return false;}
  }
  async function readJoinManifest(proof:JoinRestoreProof,credential:unknown){
    const access=await joinAccess(proof,credential,"read-manifest");
    const {r,receipt}=await checkedJoin(access,proof.manifestDigest);
    return {manifest:r.manifest,receipt,envelopeDigest:access.envelopeDigest};
  }
  async function readJoinChunk(proof:JoinRestoreProof,credential:unknown){
    if(typeof read!=="function"||!Number.isSafeInteger(proof.index)||!hash.test(proof.chunkDigest??""))throw deny();
    const access=await joinAccess(proof,credential,"read-chunk");
    const digest=proof.manifestDigest,index=proof.index!;
    const {r}=await checkedJoin(access,digest),e=entry(r.manifest,digest,index);
    if(e.chunkSHA256!==proof.chunkDigest)throw deny();
    const lease=crypto.randomUUID();
    store.atomic(tx=>{
      const current=tx.get<Row>(manifestKey(digest))!;
      requireCommitted(tx,current,digest,false);
      if(!sameEnvelope(current.envelope,r.envelope))throw deny();
      reserveLease(tx,lease,digest,index,"read",access);
    });
    try{
      const bytes=await read(e,lease);
      if(!(bytes instanceof Uint8Array)||bytes.byteLength!==Math.min(CHUNK_BYTES,r.manifest.cipherBytes-index*CHUNK_BYTES))throw deny();
      await verifyBodyHash(bytes,e.chunkSHA256);
      await authorizeLease(lease,e,"read");
      return bytes;
    }finally{store.remove("chunk:lease:"+lease);}
  }
  // Internal owner-dashboard status only. No caller-chosen scope or digest,
  // no storage read, proof consumption, receipt renewal, grant or raw data.
  // A bounded scan may conservatively report linked when evidence is absent,
  // stale, outside the approved graph, or beyond this inspection window.
  // Production runtime preflight only. A test graph or graph without an
  // independently configured matching identity cannot satisfy a live policy.
  async function verifyPolicy(raw:unknown,credential:unknown){
    const probe=parseChunkPolicyProbe(raw);
    if(!graphId||probe.graphId!==graphId)throw deny();
    if(await authenticate(probe.workspace,probe.actor_node,JSON.stringify(probe),credential)!==true)throw deny();
    return checkPolicyCurrent(probe);
  }
  // Named private signer-only capability. Never mount this on Gate.
  async function eligible(raw:unknown){
    try{await checkPolicyCurrent(parseChunkPolicyProbe(raw));return true;}catch{return false;}
  }
  async function checkPolicyCurrent(probe:ChunkPolicyProbe){
    if(!graphId||probe.graphId!==graphId)throw deny();
    await checkLive(probe);
    const rule=requireRule(store,probe,probe.policyEpoch);
    const envelope=await envelopeFor(probe);
    if(envelope.recoveryFingerprint!==probe.recoveryFingerprint||envelope.envelopeSHA256!==probe.envelopeSHA256)throw deny();
    await checkLive(probe);
    const current=requireRule(store,probe,rule.epoch),head=store.get<number>(headKey(probe))??0;
    if(probe.mode==="backup"?(head!==probe.generation-1&&head!==probe.generation):head!==probe.generation)throw deny();
    if(head>0){
      // Do not bless an existing head produced under another (e.g. synthetic)
      // graph just because the current deployment has production vars.
      const verified=store.get<VerifiedHead>(verifiedHeadKey(probe));
      if(verified?.graphId!==graphId||!hash.test(verified.digest))throw deny();
      const committed=row(verified.digest);
      if(committed.manifest.generation!==head||key(committed.manifest)!==key(probe)||!committed.receipt)throw deny();
      if(head===probe.generation){
        requireCommitted(store,committed,verified.digest,false);
        if(!sameEnvelope(committed.envelope,envelope))throw deny();
      }
    }
    return {current:true,workspace:probe.workspace,dataset:probe.dataset,sender:probe.sender,receiver:probe.receiver,
      keyId:probe.keyId,keyEpoch:probe.keyEpoch,generation:probe.generation,recoveryFingerprint:probe.recoveryFingerprint,
      envelopeSHA256:probe.envelopeSHA256,mode:probe.mode,graphId:probe.graphId,headGeneration:head,policyEpoch:current.epoch};
  }
  async function hasVerifiedBaseline(workspace:string):Promise<boolean>{
    if(!graphId||!id.test(workspace))return false;
    const heads=store.list<VerifiedHead>("chunk:verified-head:",16);
    for(const [k,head] of heads){
      if(head?.graphId!==graphId||!hash.test(head.digest))continue;
      try{
        const prior=row(head.digest);
        if(prior.manifest.workspace!==workspace||k!==verifiedHeadKey(prior.manifest))continue;
        requireCommitted(store,prior,head.digest,false);
        await checkLive(prior.manifest);
        await pinnedEnvelope(prior);
        // After async external checks, reread current head/rule and envelope
        // to reject replacement/revocation that occurred during inspection.
        const current=store.get<VerifiedHead>(k),latest=row(head.digest);
        if(current?.digest!==head.digest||current.graphId!==graphId||!sameEnvelope(prior.envelope,latest.envelope))continue;
        requireCommitted(store,latest,head.digest,false);
        return true;
      }catch{ /* fail closed; no provider errors or evidence details returned */ }
    }
    return false;
  }
  // Private metadata-only evidence for a reviewed join custody verifier.
  // Exact current committed SAME-NODE baseline, no object reads, grants,
  // recovery key or receipt renewal. A retained historical receipt may be
  // expired for transport, but its exact signed identity remains evidence.
  async function joinSourceEvidence(workspace:string,sourceNode:string,dataset:string,expectedGraph:string){
    if(!graphId||expectedGraph!==graphId||![workspace,sourceNode,dataset].every(v=>typeof v==='string'&&id.test(v)))throw deny();
    const scope={workspace,dataset,sender:sourceNode,receiver:sourceNode};const k="chunk:verified-head:"+JSON.stringify([workspace,dataset,sourceNode,sourceNode]);const head=store.get<VerifiedHead>(k);
    if(!head||head.graphId!==graphId||!hash.test(head.digest))throw deny();
    const prior=row(head.digest),m=prior.manifest;if(!Object.entries(scope).every(([field,value])=>m[field as keyof Manifest]===value))throw deny();
    const receipt=requireCommitted(store,prior,head.digest,false);await checkLive(m);
    // The original encrypted envelope and optional private workspace replica
    // are independent evidence for the same verified head. Keep both exact
    // checks but avoid serial R2/service reads.
    const [envelope,receiptDigest,workspaceRecovery]=await Promise.all([
      pinnedEnvelope(prior),sha(JSON.stringify(receipt)),
      workspaceRecoveryEnabled?workspaceEnvelopeFor(m).catch(()=>undefined):Promise.resolve(undefined)
    ]);
    const current=store.get<VerifiedHead>(k),latest=row(head.digest);if(current?.digest!==head.digest||current.graphId!==graphId||!sameEnvelope(prior.envelope,latest.envelope)||JSON.stringify(requireCommitted(store,latest,head.digest,false))!==JSON.stringify(receipt))throw deny();
    return {workspace,sourceNode,dataset,graphId,manifestDigest:head.digest,receiptDigest,generation:m.generation,keyEpoch:m.keyEpoch,recoveryFingerprint:envelope.recoveryFingerprint,policyEpoch:latest.epoch,...(workspaceRecovery?{workspaceRecoveryFingerprint:workspaceRecovery.recoveryFingerprint,workspaceRecoveryEnvelopeSHA256:workspaceRecovery.envelopeSHA256,workspaceRecoveryKeyId:workspaceRecovery.keyId}:{})};
  }
  // Exact independently provisioned root: historical receipt remains valid
  // for chain bootstrap even if transport expiry elapsed. The original
  // generation-one head, owner rule, envelope and enrolled source remain
  // current. A replacement full backup must never silently re-root deltas.
  async function physicalBaselineEvidence(p:PhysicalDeltaPolicy) {
    const c=p.chain;
    if(!graphId||c.graphId!==graphId||c.sender!==c.receiver||c.dataset!=="sqlite-db")throw deny();
    const first=row(p.baselineManifestSHA256),m=first.manifest;
    if(m.workspace!==c.workspace||m.sender!==c.sender||m.receiver!==c.sender||m.dataset!=="all"||
      m.generation!==1||m.keyId!==p.baselineKeyId||m.keyEpoch!==p.baselineKeyEpoch||
      m.policyEpoch!==p.baselinePolicyEpoch||m.graphId!==c.graphId||await sha(JSON.stringify(m))!==p.baselineManifestSHA256)throw deny();
    const verified=store.get<VerifiedHead>(verifiedHeadKey(m));
    if(verified?.digest!==p.baselineManifestSHA256||verified.graphId!==graphId)throw deny();
    const approved=requireCommitted(store,first,p.baselineManifestSHA256,false);
    const receipt=first.historicalReceipt??approved;
    if(await sha(JSON.stringify(receipt))!==c.rootReceiptSHA256||
      JSON.stringify(receipt.claims.slice(0,14))!==JSON.stringify(approved.claims.slice(0,14)))throw deny();
    const source=await pinnedEnvelope(first);
    if(source.recoveryFingerprint!==p.recoveryFingerprint||source.envelopeSHA256!==p.baselineEnvelopeSHA256||
      !verifyPhysicalReplica||await verifyPhysicalReplica(source)!==true)throw deny();
    await checkLive(m);
    const current=row(p.baselineManifestSHA256),head=store.get<VerifiedHead>(verifiedHeadKey(m));
    const currentReceipt=requireCommitted(store,current,p.baselineManifestSHA256,false);
    if(head?.digest!==p.baselineManifestSHA256||head.graphId!==graphId||
       JSON.stringify(current.historicalReceipt??currentReceipt)!==JSON.stringify(receipt)||
       !sameEnvelope(current.envelope,source))throw deny();
    return receipt;
  }
  // Owner-only, read-only inspection through the named authority status
  // binding. Progress is durable protocol evidence, not bucket inventory.
  // Existing rows without timestamps remain readable after a rolling update.
  function backupProgress(workspace:string):BackupProgress[] {
    if(!graphId||!id.test(workspace))return [];
    return store.atomic(tx=>{
      const results:BackupProgress[]=[];
      const seen=new Set<string>();
      for(const prefix of ["chunk:pending:","chunk:verified-head:"]){
        for(const [k,ref] of tx.list<{digest:string}>(prefix,16)){
          if(results.length>=16||!hash.test(ref?.digest)||seen.has(ref.digest))continue;
          try {
            const r=row(ref.digest),m=r.manifest;
            if(m.workspace!==workspace||m.graphId!==graphId||m.dataset!=="all"||m.sender!==m.receiver||
            (prefix==="chunk:pending:"?k!==pendingKey(m):k!==verifiedHeadKey(m)))continue;
            requireRule(tx,m,r.epoch);
            if(r.receipt)requireCommitted(tx,r,ref.digest,false);
            else if(prefix!=="chunk:pending:"||(tx.get<number>(headKey(m))??0)!==m.generation-1)continue;
            const stagedChunks=r.progress.filter(x=>x>=1).length;
            const promotedChunks=r.progress.filter(x=>x>=2).length;
            const verifiedChunks=r.progress.filter(x=>x===3).length;
            const verifiedBytes=r.progress.reduce((sum,x,i)=>sum+(x===3?Math.min(CHUNK_BYTES,m.cipherBytes-i*CHUNK_BYTES):0),0);
            results.push({nodeId:m.sender,generation:m.generation,totalChunks:m.chunkSHA256s.length,stagedChunks,promotedChunks,verifiedChunks,cipherBytes:m.cipherBytes,verifiedBytes,startedAt:r.startedAt??null,updatedAt:r.updatedAt??null,receiptCommitted:!!r.receipt});
            seen.add(ref.digest);
          }catch{/* Invalid/stale/fenced evidence never becomes progress. */}
        }
      }
      return results;
    });
  }
  return {setRule,initialApproved,begin,status,operation,ensure,ensureRange,authorizeLease,commit,receipt,renewReceipt,readChunk,readJoinManifest,readJoinChunk,joinCommittedChunk,verifyPolicy,eligible,hasVerifiedBaseline,joinSourceEvidence,physicalBaselineEvidence,backupProgress};
}

