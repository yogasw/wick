// Private endpoint factory. No exported fetch/routes. The operator must
// independently configure private ingress, not attach to public Gate.
import {CHUNK_BYTES,CHUNK_MANIFEST_LIMIT} from "./bounded-chunk.ts";
import {unbase64,json,readBoundedBody,requireEmptyBody} from "./private-device-http.ts";
import {parseChunkPolicyProbe} from "./chunk-policy-probe.ts";
import type {ChunkPolicyProbe} from "./chunk-policy-probe.ts";
type Phase="stage"|"promote"|"verify";
export interface ChunkCoordinatorRPC {
  receipt(raw:string,digest:string,credential:unknown):Promise<unknown>;
  begin(raw:string,digest:string,credential:unknown):Promise<unknown>;
  status(digest:string,index:number,chunkHash:string,credential:unknown):Promise<unknown>;
  operation(phase:Phase,digest:string,index:number,chunkHash:string,credential:unknown,body?:Uint8Array):Promise<unknown>;
  ensure?(digest:string,index:number,chunkHash:string,credential:unknown,body:Uint8Array):Promise<unknown>;
  ensureRange?(digest:string,index:number,rangeHash:string,count:number,credential:unknown,body:Uint8Array):Promise<unknown>;
  commit(digest:string,credential:unknown):Promise<unknown>;
  verifyPolicy?(probe:ChunkPolicyProbe,credential:unknown):Promise<unknown>;
}
export interface ChunkRecipientRPC {
  renewReceipt(raw:string,digest:string,credential:unknown):Promise<unknown>;
  readChunk(digest:string,index:number,chunkHash:string,credential:unknown):Promise<Uint8Array>;
  verifyPolicy?(probe:ChunkPolicyProbe,credential:unknown):Promise<unknown>;
}
const deny=()=>Error("chunk_http_not_authorized");
const hash=/^[a-f0-9]{64}$/u;
export function privateChunkHTTP(endpoint:string,coordinator:ChunkCoordinatorRPC,recipient?:ChunkRecipientRPC){
  const base=new URL(endpoint);
  if(base.protocol!=="https:"||base.username||base.password||base.search||base.hash||base.pathname==="/"||base.pathname.endsWith("/"))throw deny();
  return async(req:Request)=>{
    try{
      const action=req.url.startsWith(base.href+"/")?req.url.slice(base.href.length+1):"";
      if(!["receipt","begin","status","stage","promote","verify","ensure","ensure_range","commit","renew_receipt","read_chunk","verify_policy"].includes(action)||
        req.url!==base.href+"/"+action||req.method!==((action==="stage"||action==="ensure"||action==="ensure_range")?"PUT":"POST"))return json({error:"not_found"},404);
      const rawIntent=unbase64(req.headers.get("Wick-Chunk-Intent")??"",2048),rawCredential=unbase64(req.headers.get("Wick-Chunk-Credential")??"",4096);
      const credential=JSON.parse(rawCredential);
      if(action==="verify_policy"){
        const probe=parseChunkPolicyProbe(JSON.parse(rawIntent));
        if(rawIntent!==JSON.stringify(probe)||!credential||typeof credential!=="object"||Object.keys(credential).length!==4||
          !["nodeId","token","sequence","proof"].every(k=>Object.hasOwn(credential,k))||credential.nodeId!==probe.actor_node||
          typeof credential.token!=="string"||!Number.isSafeInteger(credential.sequence)||credential.sequence<1||
          typeof credential.proof!=="string"||credential.proof.length!==86)throw deny();
        await requireEmptyBody(req);
        const capability=probe.mode==="backup"?coordinator:recipient;
        if(typeof capability?.verifyPolicy!=="function")throw deny();
        const result=await capability.verifyPolicy(probe,credential) as Record<string,unknown>|null;
        const {action,actor_node,policyEpoch,...expected}=probe;
        if(!result||result.current!==true||
          !Object.entries(expected).every(([k,v])=>result[k]===v)||
          !Number.isSafeInteger(result.headGeneration)||!Number.isSafeInteger(result.policyEpoch)||
          result.policyEpoch!==policyEpoch||
          (probe.mode==="backup"?(result.headGeneration!==probe.generation-1&&result.headGeneration!==probe.generation):result.headGeneration!==probe.generation))throw deny();
        return json({current:true,...expected,headGeneration:result.headGeneration,policyEpoch:result.policyEpoch});
      }
      const {workspace,actor_node,manifestSHA256,index,chunkSHA256,count}=JSON.parse(rawIntent);
      const indexed=["status","stage","promote","verify","ensure","ensure_range","read_chunk"].includes(action);
      const canonical=indexed?{action,workspace,actor_node,manifestSHA256,index,chunkSHA256,...(action==="ensure_range"?{count}:{})}:{action,workspace,actor_node,manifestSHA256};
      if(rawIntent!==JSON.stringify(canonical)||typeof workspace!=="string"||typeof actor_node!=="string"||!workspace||!actor_node||typeof manifestSHA256!=="string"||!hash.test(manifestSHA256)||
        (indexed&&(!Number.isSafeInteger(index)||index<0||typeof chunkSHA256!=="string"||!hash.test(chunkSHA256)))||
        (action==="ensure_range"&&(!Number.isSafeInteger(count)||count<2||count>4||index+count>512))||
        !credential||typeof credential!=="object"||Object.keys(credential).length!==4||
        !["nodeId","token","sequence","proof"].every(k=>Object.hasOwn(credential,k))||
        credential.nodeId!==actor_node||typeof credential.token!=="string"||
        !Number.isSafeInteger(credential.sequence)||credential.sequence<1||
        typeof credential.proof!=="string"||credential.proof.length!==86)throw deny();
      if(action==="receipt"||action==="begin"||action==="renew_receipt"){
        if(req.headers.get("content-type")!=="application/json")throw deny();
        const manifest=new TextDecoder("utf-8",{fatal:true}).decode(await readBoundedBody(req,CHUNK_MANIFEST_LIMIT));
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
        const started=await coordinator.begin(manifest,manifestSHA256,credential) as {manifestSHA256?:string,ensureProtocol?:number,progress?:string}|null;
        // Advertise only from an authenticated begin and the actual authority
        // capability. Old Gate/authority deployments retain the legacy flow.
        const headers:Record<string,string>={"cache-control":"no-store"};
        if(started?.manifestSHA256===manifestSHA256&&(started.ensureProtocol===1||started.ensureProtocol===2)&&typeof started.progress==="string"&&/^[0-3]{1,512}$/u.test(started.progress)&&typeof coordinator.ensure==="function"){
          headers["Wick-Chunk-Ensure"]=started.ensureProtocol===2&&typeof coordinator.ensureRange==="function"?"v2":"v1";
          headers["Wick-Chunk-Progress"]=started.progress;
        }
        return new Response(null,{status:204,headers});
      }
      if(action==="stage"||action==="ensure"||action==="ensure_range"){
        if(req.headers.get("content-type")!=="application/octet-stream")throw deny();
        const body=await readBoundedBody(req,CHUNK_BYTES*(action==="ensure_range"?count:1));
        if(action==="ensure_range"){
          if(typeof coordinator.ensureRange!=="function")throw deny();
          await coordinator.ensureRange(manifestSHA256,index,chunkSHA256,count,credential,body);
        }else if(action==="ensure"){
          if(typeof coordinator.ensure!=="function")throw deny();
          await coordinator.ensure(manifestSHA256,index,chunkSHA256,credential,body);
        }else await coordinator.operation(action,manifestSHA256,index,chunkSHA256,credential,body);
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
    }catch(e){
      // Fixed denial codes pass through; anything else stays opaque but its
      // sanitized, bounded message is logged so the live log names it.
      const message=e instanceof Error?e.message:"",action=req.url.startsWith(base.href+"/")?req.url.slice(base.href.length+1,base.href.length+24):"";
      console.warn(JSON.stringify({event:"chunk_http_denied",action:action.replace(/[^a-z_]/gu,""),
        message:message.replace(/[^A-Za-z0-9_:. -]/gu,"?").slice(0,160)}));
      if(/^chunk_denied:[a-z0-9_-]{1,96}$/u.test(message))return json({error:message},403);
      return json({error:"chunk_operation_unavailable"},403);
    }
  };
}


