// Private native envelope endpoint factory. Only machine ingress may mount
// these exact proof-gated operations. No policy, grant, readiness, key
// generation, raw key, or arbitrary storage route.
import {KEY_ENVELOPE_MIN,KEY_ENVELOPE_LIMIT,parseEnvelopeScope,ADOPTED_COPY} from "./key-envelope-registry.ts";
import type {EnvelopeScope} from "./key-envelope-registry.ts";
import {unbase64,json,readBoundedBody,requireEmptyBody} from "./private-device-http.ts";
export interface KeyEnvelopePublisherRPC {
  publish(scope:EnvelopeScope,opaque:Uint8Array,credential:unknown):Promise<unknown>;
}
export interface KeyEnvelopeRecipientRPC {
  read(scope:EnvelopeScope,credential:unknown):Promise<Uint8Array|null>;
  readMirror?(scope:EnvelopeScope,actor:string,credential:unknown):Promise<Uint8Array|null>;
}
const deny=()=>Error("key_envelope_http_not_authorized");
const sha=async(bytes:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",bytes)),b=>b.toString(16).padStart(2,"0")).join("");
export function privateKeyEnvelopeHTTP(endpoint:string,publisher:KeyEnvelopePublisherRPC,recipient:KeyEnvelopeRecipientRPC){
  const base=new URL(endpoint);
  if(base.protocol!=="https:"||base.username||base.password||base.search||base.hash||base.pathname==="/"||base.pathname.endsWith("/"))throw deny();
  return async(req:Request)=>{
    try{
      const action=req.url.startsWith(base.href+"/")?req.url.slice(base.href.length+1):"";
      if(!["store_key_envelope","read_key_envelope"].includes(action)||req.url!==base.href+"/"+action||
        req.method!==(action==="store_key_envelope"?"PUT":"POST"))return json({error:"not_found"},404);
      const rawIntent=unbase64(req.headers.get("Wick-Key-Intent")??"",2048),rawCredential=unbase64(req.headers.get("Wick-Key-Credential")??"",4096);
      const intent=JSON.parse(rawIntent);
      const {workspace,actor_node,purpose,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256}=intent;
      const canonical={action,workspace,actor_node,purpose,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256};
      const scope=parseEnvelopeScope({purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256});
      if(scope.purpose==="workspace-recovery"&&action!=="store_key_envelope")throw deny();
      // workspace-delta is read by an approved mirror, never by its custody receiver.
      const mirror=action==="read_key_envelope"&&scope.purpose==="workspace-delta";
      if(mirror&&(typeof actor_node!=="string"||actor_node===scope.sender||actor_node===scope.receiver||!recipient.readMirror))throw deny();
      const actor=action==="store_key_envelope"?scope.sender:mirror?actor_node:scope.receiver;
      const credential=JSON.parse(rawCredential);
      if(rawIntent!==JSON.stringify(canonical)||actor_node!==actor||
        !credential||typeof credential!=="object"||Object.keys(credential).length!==4||
        !["nodeId","token","sequence","proof"].every(k=>Object.hasOwn(credential,k))||
        credential.nodeId!==actor||typeof credential.token!=="string"||
        !Number.isSafeInteger(credential.sequence)||credential.sequence<1||
        typeof credential.proof!=="string"||credential.proof.length!==86)throw deny();
      if(action==="store_key_envelope"){
        if(req.headers.get("content-type")!=="application/octet-stream"||Number(req.headers.get("content-length"))<KEY_ENVELOPE_MIN)throw deny();
        const bytes=await readBoundedBody(req,KEY_ENVELOPE_LIMIT);
        if(bytes.byteLength<KEY_ENVELOPE_MIN||await sha(bytes)!==scope.envelopeSHA256)throw deny();
        const response=await publisher.publish(scope,bytes,credential) as {envelopeSHA256?:unknown,stored?:unknown,created?:unknown}|null;
        if(response?.envelopeSHA256!==scope.envelopeSHA256||response.stored!==true||typeof response.created!=="boolean")throw deny();
        return json({envelopeSHA256:scope.envelopeSHA256,stored:true,created:response.created});
      }
      await requireEmptyBody(req);
      const bytes=mirror?await recipient.readMirror!(scope,actor,credential):await recipient.read(scope,credential);
      // Only the independently authenticated recipient registry may return
      // authoritative absence. Missing keys are not a regenerate fallback.
      if(bytes===null)return json({status:"absent"},404,{"Wick-Key-Status":"absent"});
      if(!(bytes instanceof Uint8Array)||bytes.byteLength<KEY_ENVELOPE_MIN||bytes.byteLength>KEY_ENVELOPE_LIMIT||
          (await sha(bytes)!==scope.envelopeSHA256&&!(mirror&&scope.envelopeSHA256===ADOPTED_COPY)))throw deny();
      return new Response(Uint8Array.from(bytes),{status:200,headers:{"content-type":"application/octet-stream","content-length":String(bytes.byteLength),"cache-control":"no-store"}});
    }catch{return json({error:"key_envelope_operation_unavailable"},403);}
  };
}
