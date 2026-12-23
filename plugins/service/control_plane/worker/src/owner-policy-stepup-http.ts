// Optional integration seam for the existing Gate owner wrapper. It is NOT
// mounted by default and cannot be reached through machine ingress.
import {verifyOwner,sameOriginMutation} from "./auth.ts";
import type {WorkerEnv} from "./types.ts";
interface Env extends WorkerEnv{
  GATE_OWNER_POLICY_STEPUP_ENABLED?:string;
  OWNER_POLICY_STEPUP?:{begin(kind:unknown,proposal:unknown,proof:unknown):Promise<unknown>;finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown):Promise<unknown>};
}
const paths=new Set(["/v1/owner/policy/challenge","/v1/owner/policy/commit"]);
const headers={"content-type":"application/json","cache-control":"private, no-store","x-content-type-options":"nosniff"};
const reply=(status:number,result:unknown)=>Response.json(result,{status,headers});
const exact=(v:unknown,keys:string[])=>v!==null&&typeof v==="object"&&!Array.isArray(v)&&Object.keys(v).length===keys.length&&keys.every(k=>Object.hasOwn(v,k));
async function read(request:Request){
  const limit=16384,reader=request.body?.getReader();
  if(!reader)throw Error("invalid_body");
  const buffer=new Uint8Array(limit);let length=0;
  try{while(true){const part=await reader.read();if(part.done)break;if(length+part.value.length>limit){await reader.cancel();throw Error("too_large");}buffer.set(part.value,length);length+=part.value.length;}}
  finally{reader.releaseLock();}
  return JSON.parse(new TextDecoder("utf-8",{fatal:true}).decode(buffer.subarray(0,length)));
}
export async function ownerPolicyStepUpHTTP(request:Request,env:Env):Promise<Response|null>{
  const url=new URL(request.url);
  if(!paths.has(url.pathname))return null;
  if(env.GATE_OWNER_POLICY_STEPUP_ENABLED!=="true"||!env.OWNER_POLICY_STEPUP||url.origin!==env.DASHBOARD_ORIGIN||url.search||request.method!=="POST")return reply(404,{error:"not_found"});
  if(!sameOriginMutation(request,env)||!await verifyOwner(request,env,{maxTokenAgeSeconds:60}))return reply(403,{error:"owner_reauth"});
  try{
    if(request.headers.get("content-type")!=="application/json")return reply(400,{error:"invalid_request"});
    const input=await read(request);
    const commit=url.pathname.endsWith("/commit");
    if(!exact(input,commit?["kind","proposal","assertion"]:["kind","proposal"])||!["chunk","envelope","baseline"].includes(input.kind))return reply(400,{error:"invalid_request"});
    const proof={jwt:request.headers.get("cf-access-jwt-assertion"),origin:request.headers.get("origin")};
    const result=commit?await env.OWNER_POLICY_STEPUP.finish(input.kind,input.proposal,proof,input.assertion):await env.OWNER_POLICY_STEPUP.begin(input.kind,input.proposal,proof);
    if(!result)return reply(403,{error:"stepup_denied"});
    // Allowlist all returned fields instead of forwarding private provider
    // diagnostics, Access proof, keys or policy records.
    if(commit){
      if(input.kind==="baseline"){
        if(!exact(result,["trust","policy","owner_public_der"]))throw Error("invalid_response");
        const r=result as {trust:unknown,policy:unknown,owner_public_der:unknown};
        const b64=(v:unknown,max:number):v is string=>typeof v==="string"&&v.length>0&&v.length<=max&&/^[A-Za-z0-9+/]+={0,2}$/u.test(v)&&v.length%4===0;
        if(typeof r.trust!=="string"||r.trust.length>8192||typeof r.policy!=="string"||r.policy.length>8192||!b64(r.owner_public_der,1024))throw Error("invalid_response");
        const t=JSON.parse(r.trust),p=JSON.parse(r.policy);
        const sorted=(v:unknown):unknown=>Array.isArray(v)?v.map(sorted):v&&typeof v==="object"?Object.fromEntries(Object.entries(v).sort(([a],[b])=>a<b?-1:a>b?1:0).map(([k,x])=>[k,sorted(x)])):v;
        const same=(a:unknown,b:unknown)=>JSON.stringify(sorted(a))===JSON.stringify(sorted(b));
        if(!exact(t,["trust","signature"])||!exact(p,["policy","signature"])||!b64(t.signature,128)||!b64(p.signature,128)||!same(t.trust,input.proposal?.trust)||!same(p.policy,input.proposal?.policy))throw Error("invalid_response");
        return reply(200,{trust:r.trust,policy:r.policy,owner_public_der:r.owner_public_der});
      }
      const field=input.kind==="chunk"?"epoch":"revision";
      if(!exact(result,[field])||!Number.isSafeInteger((result as Record<string,unknown>)[field]))throw Error("invalid_response");
      return reply(200,{[field]:(result as Record<string,unknown>)[field]});
    }
    if(!exact(result,["challenge","rpId","allowCredentials","userVerification","timeout"]))throw Error("invalid_response");
    const r=result as {challenge:string,rpId:string,allowCredentials:unknown[],userVerification:string,timeout:number};
    if(!/^[A-Za-z0-9_-]{43}$/u.test(r.challenge)||r.rpId!==url.hostname||r.userVerification!=="required"||
      r.timeout!==45000||!Array.isArray(r.allowCredentials)||r.allowCredentials.length!==1||!exact(r.allowCredentials[0],["type","id"]))throw Error("invalid_response");
    const cred=r.allowCredentials[0] as {type:string,id:string};
    if(cred.type!=="public-key"||typeof cred.id!=="string"||!/^[A-Za-z0-9_-]{1,1366}$/u.test(cred.id))throw Error("invalid_response");
    return reply(200,{challenge:r.challenge,rpId:r.rpId,allowCredentials:[{type:"public-key",id:cred.id}],userVerification:"required",timeout:45000});
  }catch{return reply(503,{error:"stepup_unavailable"});}
}
