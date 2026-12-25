// Bounded proof-v1 native machine ingress. No grant or raw storage access.
import {canonicalPhysicalChain,parsePhysicalManifest,physicalCipherLimit} from './physical-delta-authority.ts';
import type {PhysicalChain,Receipt} from './physical-delta-authority.ts';
import {physicalHex} from './physical-delta-policy.ts';
import {json,readBoundedBody,unbase64} from './private-device-http.ts';
export interface PhysicalDeltaRPC {
  initialize(chain:PhysicalChain,credential:unknown):Promise<{generation:number,receiptSHA256:string}>;
  status(chain:PhysicalChain,credential:unknown):Promise<{generation:number,receiptSHA256:string}>;
  receipt(raw:string,credential:unknown):Promise<Receipt|null>;
  publish(raw:string,body:Uint8Array,credential:unknown):Promise<Receipt>;
  next(chain:PhysicalChain,generation:number,credential:unknown):Promise<{manifest:string,receipt:Receipt}|null>;
  read(raw:string,credential:unknown):Promise<Uint8Array>;
}
const deny=()=>Error('physical_delta_http_denied');
const dec=new TextDecoder('utf-8',{fatal:true});
const id=/^[A-Za-z0-9._-]{1,128}$/u,hash=/^[a-f0-9]{64}$/u;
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
        if(c.workspace!==workspace||c.sender!==i.actor_node||c.receiver!==i.actor_node)throw deny();
        if(op==='initialize')return json(await rpc.initialize(c,credential));
        if(op==='status')return json(await rpc.status(c,credential));
        if(raw!==JSON.stringify({chain:c,generation:data.generation})||!Number.isSafeInteger(data.generation)||data.generation<2)throw deny();
        return json({entry:await rpc.next(c,data.generation,credential)});
      }
      const m=parsePhysicalManifest(raw);
      if(m.workspace!==workspace||m.sender!==i.actor_node||m.receiver!==i.actor_node)throw deny();
      if(op==='publish')return json(await rpc.publish(raw,await readBoundedBody(req,physicalCipherLimit),credential));
      if(op==='receipt'){
        const receipt=await rpc.receipt(raw,credential);
        return receipt===null?json({status:'absent'},404,{'Wick-Physical-Status':'absent'}):json(receipt);
      }
      const body=await rpc.read(raw,credential);
      if(!(body instanceof Uint8Array)||body.length!==m.cipherBytes||await physicalHex(body)!==m.cipherSHA256)throw deny();
      return new Response(Uint8Array.from(body),{headers:{'content-type':'application/octet-stream','content-length':String(body.length),'cache-control':'no-store'}});
    }catch{return json({error:'physical_delta_unavailable'},403);}
  };
}
