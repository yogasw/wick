// Bounded proof-v1 native machine ingress. No grant or raw storage access.
import {canonicalPhysicalChain,parsePhysicalManifest,physicalCipherLimit,physicalReceiptBody} from './physical-delta-authority.ts';
import type {PhysicalChain,PhysicalDelta,Receipt} from './physical-delta-authority.ts';
import {physicalHex,physicalSignature} from './physical-delta-policy.ts';
import {json,readBoundedBody,unbase64} from './private-device-http.ts';
import {goJSON} from './logical-apply-permit.ts';
export interface PhysicalDeltaRPC {
  initialize(chain:PhysicalChain,credential:unknown):Promise<{generation:number,receiptSHA256:string}>;
  status(chain:PhysicalChain,credential:unknown):Promise<{generation:number,receiptSHA256:string}>;
  receipt(raw:string,credential:unknown):Promise<Receipt|null>;
  publish(raw:string,body:Uint8Array,credential:unknown):Promise<Receipt>;
  next(chain:PhysicalChain,generation:number,credential:unknown,actor?:string):Promise<{manifest:string,receipt:Receipt}|null>;
  read(raw:string,credential:unknown,actor?:string):Promise<Uint8Array>;
}
const deny=()=>Error('physical_delta_http_denied');
const dec=new TextDecoder('utf-8',{fatal:true});
const id=/^[A-Za-z0-9._-]{1,128}$/u,hash=/^[a-f0-9]{64}$/u;
// The native decoder checks the exact Go JSON bytes. Never forward an
// unordered RPC object, or re-sign/rewrite an opaque signed receipt body.
function exactFields(value:unknown,fields:readonly string[]):value is Record<string,unknown>{
  return value!==null&&typeof value==='object'&&!Array.isArray(value)&&
    Object.keys(value).length===fields.length&&fields.every(k=>Object.hasOwn(value,k));
}
function canonicalHead(value:unknown,chain:PhysicalChain){
  if(!exactFields(value,['generation','receiptSHA256'])||
    typeof value.generation!=='number'||!Number.isSafeInteger(value.generation)||value.generation<1||
    typeof value.receiptSHA256!=='string'||!hash.test(value.receiptSHA256)||
    (value.generation===1&&value.receiptSHA256!==chain.rootReceiptSHA256))throw deny();
  return {generation:value.generation,receiptSHA256:value.receiptSHA256};
}
async function canonicalReceipt(value:unknown,raw:string,manifest:PhysicalDelta):Promise<Receipt>{
  if(!exactFields(value,['body','signature'])||typeof value.body!=='string'||
    typeof value.signature!=='string'||value.body!==physicalReceiptBody(await physicalHex(raw),manifest))throw deny();
  physicalSignature(value.signature);
  return {body:value.body,signature:value.signature};
}
async function canonicalEntry(value:unknown,chain:PhysicalChain,generation:number){
  if(value===null)return null;
  if(!exactFields(value,['manifest','receipt'])||typeof value.manifest!=='string')throw deny();
  const manifest=parsePhysicalManifest(value.manifest);
  if(manifest.generation!==generation||
    (Object.keys(chain) as (keyof PhysicalChain)[]).some(k=>chain[k]!==manifest[k]))throw deny();
  return {manifest:value.manifest,receipt:await canonicalReceipt(value.receipt,value.manifest,manifest)};
}
function canonicalJSON(value:unknown):Response {
  return new Response(goJSON(value),{headers:{'content-type':'application/json','cache-control':'no-store'}});
}
export function privatePhysicalDeltaHTTP(endpoint:string,rpc:PhysicalDeltaRPC,workspace:string){
  const base=new URL(endpoint);
  if(base.protocol!=='https:'||base.username||base.password||base.search||base.hash||base.pathname!=='/v1/physical-delta'||!id.test(workspace))throw deny();
  return async(req:Request)=>{
    try{
      const op=req.url.startsWith(base.href+'/')?req.url.slice(base.href.length+1):'';
      if(!['initialize','status','receipt','publish','next','read'].includes(op)||req.url!==base.href+'/'+op||
        req.method!==(op==='publish'?'PUT':'POST'))return json({error:'not_found'},404);
      const action=({initialize:'initialize_physical_delta',status:'physical_delta_status',receipt:'receipt',publish:'publish',next:'physical_delta_next',read:'physical_delta_read'} as const)[op as 'initialize'];
      const intentRaw=unbase64(req.headers.get('Wick-Physical-Intent')??'',2048),i=JSON.parse(intentRaw);
      const credential=JSON.parse(unbase64(req.headers.get('Wick-Physical-Credential')??'',4096));
      if(!i||intentRaw!==JSON.stringify({action,workspace,actor_node:i.actor_node,manifestSHA256:i.manifestSHA256})||
        !id.test(i.actor_node)||!hash.test(i.manifestSHA256)||!credential||typeof credential!=='object'||Object.keys(credential).length!==4||
        !['nodeId','token','sequence','proof'].every(k=>Object.hasOwn(credential,k))||credential.nodeId!==i.actor_node||
        typeof credential.token!=='string'||!Number.isSafeInteger(credential.sequence)||credential.sequence<1||typeof credential.proof!=='string'||credential.proof.length!==86)throw deny();
      let raw:string;
      if(op==='publish'){
        if(req.headers.get('content-type')!=='application/octet-stream')throw deny();
        raw=unbase64(req.headers.get('Wick-Physical-Manifest')??'',8192);
      }else{
        if(req.headers.get('content-type')!=='application/json'||req.headers.has('Wick-Physical-Manifest'))throw deny();
        raw=dec.decode(await readBoundedBody(req,4096));
      }
      if(await physicalHex(raw)!==i.manifestSHA256)throw deny();
      if(op==='initialize'||op==='status'||op==='next'){
        const data=JSON.parse(raw),c=canonicalPhysicalChain(op==='next'?data.chain:data);
        // next: a different actor is a read-only mirror; the authority checks it.
        const mirrorActor=op==='next'&&c.sender===c.receiver&&i.actor_node!==c.sender;
        if(c.workspace!==workspace||!mirrorActor&&(c.sender!==i.actor_node||c.receiver!==i.actor_node))throw deny();
        if(op==='initialize'||op==='status'){
          if(raw!==JSON.stringify(c))throw deny();
          const value=op==='initialize'?await rpc.initialize(c,credential):await rpc.status(c,credential);
          return canonicalJSON(canonicalHead(value,c));
        }
        if(raw!==JSON.stringify({chain:c,generation:data.generation})||!Number.isSafeInteger(data.generation)||data.generation<2)throw deny();
        return canonicalJSON({entry:await canonicalEntry(await rpc.next(c,data.generation,credential,...(mirrorActor?[i.actor_node]:[])),c,data.generation)});
      }
      const m=parsePhysicalManifest(raw);
      const mirrorRead=op==='read'&&m.sender===m.receiver&&i.actor_node!==m.sender;
      if(m.workspace!==workspace||!mirrorRead&&(m.sender!==i.actor_node||m.receiver!==i.actor_node))throw deny();
      if(op==='publish'){
        const receipt=await rpc.publish(raw,await readBoundedBody(req,physicalCipherLimit),credential);
        return canonicalJSON(await canonicalReceipt(receipt,raw,m));
      }
      if(op==='receipt'){
        const receipt=await rpc.receipt(raw,credential);
        return receipt===null?json({status:'absent'},404,{'Wick-Physical-Status':'absent'}):canonicalJSON(await canonicalReceipt(receipt,raw,m));
      }
      const body=await rpc.read(raw,credential,...(mirrorRead?[i.actor_node]:[]));
      if(!(body instanceof Uint8Array)||body.length!==m.cipherBytes||await physicalHex(body)!==m.cipherSHA256)throw deny();
      return new Response(Uint8Array.from(body),{headers:{'content-type':'application/octet-stream','content-length':String(body.length),'cache-control':'no-store'}});
    }catch{return json({error:'physical_delta_unavailable'},403);}
  };
}
