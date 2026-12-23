// Private endpoint factory. No exported fetch/routes. The operator must
// independently configure private ingress, not attach to public Gate.
import {CHUNK_BYTES,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
type Phase="stage"|"promote"|"verify";
export interface ChunkCoordinatorRPC {
  receipt(raw:string,digest:string,credential:unknown):Promise<unknown>;
  begin(raw:string,digest:string,credential:unknown):Promise<unknown>;
  status(digest:string,index:number,chunkHash:string,credential:unknown):Promise<unknown>;
  operation(phase:Phase,digest:string,index:number,chunkHash:string,credential:unknown,body?:Uint8Array):Promise<unknown>;
  commit(digest:string,credential:unknown):Promise<unknown>;
}
export interface ChunkRecipientRPC {
  renewReceipt(raw:string,digest:string,credential:unknown):Promise<unknown>;
  readChunk(digest:string,index:number,chunkHash:string,credential:unknown):Promise<Uint8Array>;
}
const deny=()=>Error("chunk_http_not_authorized");
const hash=/^[a-f0-9]{64}$/u;
const unbase64=(s:string,max:number)=>{
  if(s.length<1||s.length>max||!/^[A-Za-z0-9_-]+$/u.test(s))throw deny();
  const decoded=atob(s.replaceAll("-","+").replaceAll("_","/"));
  if(btoa(decoded).replaceAll("+","-").replaceAll("/","_").replace(/=+$/u,"")!==s)throw deny();
  return new TextDecoder("utf-8",{fatal:true}).decode(Uint8Array.from(decoded,c=>c.charCodeAt(0)));
};
const json=(obj:unknown,status=200,headers:Record<string,string>={})=>new Response(JSON.stringify(obj),{status,headers:{"content-type":"application/json","cache-control":"no-store",...headers}});
async function read(req:Request,max:number){
  const length=req.headers.get("content-length");
  if(!length||!/^[1-9][0-9]*$/u.test(length)||Number(length)>max||!req.body)throw deny();
  const bytes=new Uint8Array(Number(length)),r=req.body.getReader();let n=0;
  try{for(;;){const next=await r.read();if(next.done)break;if(n+next.value.length>bytes.length)throw deny();bytes.set(next.value,n);n+=next.value.length;}}
  catch(e){await r.cancel().catch(()=>{});throw e;}finally{r.releaseLock();}
  if(n!==bytes.length)throw deny();return bytes;
}
async function requireEmptyBody(req:Request){
  if((req.headers.get("content-length")??"0")!=="0")throw deny();
  // Network-created Requests can expose an empty ReadableStream rather than
  // null even when Content-Length is zero. Confirm EOF instead of treating
  // that transport representation as data. Any yielded chunk is denied.
  if(req.body===null)return;
  const reader=req.body.getReader();
  try{
    const first=await reader.read();
    if(!first.done){await reader.cancel().catch(()=>{});throw deny();}
  }finally{reader.releaseLock();}
}
export function privateChunkHTTP(endpoint:string,coordinator:ChunkCoordinatorRPC,recipient?:ChunkRecipientRPC){
  const base=new URL(endpoint);
  if(base.protocol!=="https:"||base.username||base.password||base.search||base.hash||base.pathname==="/"||base.pathname.endsWith("/"))throw deny();
  return async(req:Request)=>{
    try{
      const action=req.url.startsWith(base.href+"/")?req.url.slice(base.href.length+1):"";
      if(!["receipt","begin","status","stage","promote","verify","commit","renew_receipt","read_chunk"].includes(action)||
        req.url!==base.href+"/"+action||req.method!==(action==="stage"?"PUT":"POST"))return json({error:"not_found"},404);
      const rawIntent=unbase64(req.headers.get("Wick-Chunk-Intent")??"",2048),rawCredential=unbase64(req.headers.get("Wick-Chunk-Credential")??"",4096);
      const {workspace,actor_node,manifestSHA256,index,chunkSHA256}=JSON.parse(rawIntent),credential=JSON.parse(rawCredential);
      const indexed=["status","stage","promote","verify","read_chunk"].includes(action);
      const canonical=indexed?{action,workspace,actor_node,manifestSHA256,index,chunkSHA256}:{action,workspace,actor_node,manifestSHA256};
      if(rawIntent!==JSON.stringify(canonical)||typeof workspace!=="string"||typeof actor_node!=="string"||!workspace||!actor_node||typeof manifestSHA256!=="string"||!hash.test(manifestSHA256)||
        (indexed&&(!Number.isSafeInteger(index)||index<0||typeof chunkSHA256!=="string"||!hash.test(chunkSHA256)))||
        !credential||typeof credential!=="object"||Object.keys(credential).length!==4||
        !["nodeId","token","sequence","proof"].every(k=>Object.hasOwn(credential,k))||
        credential.nodeId!==actor_node||typeof credential.token!=="string"||
        !Number.isSafeInteger(credential.sequence)||credential.sequence<1||
        typeof credential.proof!=="string"||credential.proof.length!==86)throw deny();
      if(action==="receipt"||action==="begin"||action==="renew_receipt"){
        if(req.headers.get("content-type")!=="application/json")throw deny();
        const manifest=new TextDecoder("utf-8",{fatal:true}).decode(await read(req,CHUNK_MANIFEST_LIMIT));
        if(action==="renew_receipt"){
          if(!recipient)throw deny();
          const renewed=await recipient.renewReceipt(manifest,manifestSHA256,credential);
          if(!renewed)throw deny();
          return json(renewed);
        }
        if(action==="receipt"){
          const receipt=await coordinator.receipt(manifest,manifestSHA256,credential);
          if(receipt===null)return json({status:"absent"},404,{"Wick-Chunk-Status":"absent"});
          if(!receipt)throw deny();return json(receipt);
        }
        await coordinator.begin(manifest,manifestSHA256,credential);return new Response(null,{status:204});
      }
      if(action==="stage"){
        if(req.headers.get("content-type")!=="application/octet-stream")throw deny();
        await coordinator.operation(action,manifestSHA256,index,chunkSHA256,credential,await read(req,CHUNK_BYTES));
      }else{
        await requireEmptyBody(req);
        if(action==="read_chunk"){
          if(!recipient)throw deny();
          const bytes=await recipient.readChunk(manifestSHA256,index,chunkSHA256,credential);
          if(!(bytes instanceof Uint8Array)||bytes.byteLength<1||bytes.byteLength>CHUNK_BYTES)throw deny();
          return new Response(Uint8Array.from(bytes),{status:200,headers:{"content-type":"application/octet-stream","content-length":String(bytes.byteLength),"cache-control":"no-store"}});
        }
        if(action==="status")return json(await coordinator.status(manifestSHA256,index,chunkSHA256,credential));
        if(action==="commit")return json(await coordinator.commit(manifestSHA256,credential));
        await coordinator.operation(action as Phase,manifestSHA256,index,chunkSHA256,credential);
      }
      return new Response(null,{status:204});
    }catch{return json({error:"chunk_operation_unavailable"},403);}
  };
}

