// Proof-v1 only, bounded private machine ingress. No public grant issuance,
// object names, bucket credentials, or remote database mutation.
import {unbase64,json,readBoundedBody,requireEmptyBody} from './private-device-http.ts';
import {KEY_ENVELOPE_LIMIT,KEY_ENVELOPE_MIN} from './key-envelope-registry.ts';
import {CHUNK_BYTES} from './bounded-chunk.ts';
import type {JoinRestoreProof,JoinRestoreAction,JoinRestorePreview} from './join-r2-restore-policy.ts';
export interface JoinR2EnvelopeRPC {poll(actor:string,c:unknown,ticketHash?:string):Promise<unknown>;publish(p:JoinRestoreProof,b:Uint8Array,c:unknown):Promise<unknown>;read(p:JoinRestoreProof,c:unknown):Promise<Uint8Array>;readWorkspaceKey?(p:JoinRestoreProof,c:unknown):Promise<Uint8Array>;reportPreview(p:JoinRestoreProof,v:JoinRestorePreview,c:unknown):Promise<unknown>}
export interface JoinR2ChunkRPC {readManifest(p:JoinRestoreProof,c:unknown):Promise<unknown>;readChunk(p:JoinRestoreProof,c:unknown):Promise<Uint8Array>}
const id=/^[A-Za-z0-9_-]{1,64}$/,token=/^[A-Za-z0-9_-]{43}$/,hash=/^[a-f0-9]{64}$/;
const text=(v:unknown,r:RegExp)=>typeof v==='string'&&r.test(v);
const deny=()=>Error('join_r2_machine_denied');
const binary=(b:Uint8Array,max:number)=>{if(!(b instanceof Uint8Array)||!b.length||b.length>max)throw deny();return new Response(Uint8Array.from(b),{headers:{'content-type':'application/octet-stream','cache-control':'no-store'}})};
export function privateJoinR2HTTP(endpoint:string,workspace:string,envelope:JoinR2EnvelopeRPC,chunks:JoinR2ChunkRPC){
 const base=new URL(endpoint);
 if(base.protocol!=='https:'||base.username||base.password||base.search||base.hash||base.pathname!=='/v1/database-join/r2'||!id.test(workspace))throw deny();
 return async(req:Request)=>{
  try{
   const op=req.url.startsWith(base.href+'/')?req.url.slice(base.href.length+1):'';
   if(!['poll','publish_envelope','read_envelope','read_workspace_key','read_manifest','read_chunk','report_preview'].includes(op)||req.url!==base.href+'/'+op||req.method!==(op==='publish_envelope'?'PUT':'POST'))return json({error:'not_found'},404);
   const raw=unbase64(req.headers.get('Wick-Join-Intent')??'',2048),i=JSON.parse(raw),c=JSON.parse(unbase64(req.headers.get('Wick-Join-Credential')??'',4096));
   if(!i||i.action!=='join_r2_'+op||i.workspace!==workspace||!text(i.actor_node,id)||!c||typeof c!=='object'||Array.isArray(c)||Object.keys(c).length!==4||!['nodeId','token','sequence','proof'].every(k=>Object.hasOwn(c,k))||c.nodeId!==i.actor_node||typeof c.token!=='string'||!Number.isSafeInteger(c.sequence)||c.sequence<1||typeof c.proof!=='string'||c.proof.length!==86)throw deny();
   const common={action:i.action,workspace,actor_node:i.actor_node};
   if(op==='poll'){
    const selected=Object.hasOwn(i,'ticketHash');
    if(selected&&!text(i.ticketHash,token)||raw!==JSON.stringify({...common,...(selected?{ticketHash:i.ticketHash}:{})}))throw deny();await requireEmptyBody(req);
    return json({permit:await envelope.poll(i.actor_node,c,selected?i.ticketHash:undefined)??null});
   }
   if(!text(i.ticketHash,token)||!text(i.manifestDigest,hash)||!text(i.recipientNode,id))throw deny();
   const envelopeOp=op==='publish_envelope'||op==='read_envelope'||op==='read_workspace_key',chunkOp=op==='read_chunk';
   if(op==='report_preview'&&!text(i.previewDigest,hash)||envelopeOp&&!text(i.envelopeDigest,hash)||op==='publish_envelope'&&!text(i.schemaDigest,hash)||chunkOp&&(!Number.isSafeInteger(i.index)||i.index<0||i.index>=512||!text(i.chunkDigest,hash)))throw deny();
   const exact={...common,ticketHash:i.ticketHash,manifestDigest:i.manifestDigest,recipientNode:i.recipientNode,...(envelopeOp?{envelopeDigest:i.envelopeDigest}:{}),...(op==='publish_envelope'?{schemaDigest:i.schemaDigest}:{}),...(chunkOp?{index:i.index,chunkDigest:i.chunkDigest}:{}),...(op==='report_preview'?{previewDigest:i.previewDigest}:{})};
   if(raw!==JSON.stringify(exact))throw deny();
   const proof:JoinRestoreProof={actor:i.actor_node,action:op.replaceAll('_','-') as JoinRestoreAction,ticketHash:i.ticketHash,manifestDigest:i.manifestDigest,recipientNode:i.recipientNode,...(envelopeOp?{envelopeDigest:i.envelopeDigest}:{}),...(op==='publish_envelope'?{schemaDigest:i.schemaDigest}:{}),...(chunkOp?{index:i.index,chunkDigest:i.chunkDigest}:{}),...(op==='report_preview'?{previewDigest:i.previewDigest}:{})};
   if(op==='publish_envelope'){
    if(req.headers.get('content-type')!=='application/octet-stream')throw deny();
    const body=await readBoundedBody(req,KEY_ENVELOPE_LIMIT);
    if(body.length<KEY_ENVELOPE_MIN)throw deny();
    return json(await envelope.publish(proof,body,c));
   }
   if(op==='report_preview'){if(req.headers.get('content-type')!=='application/json')throw deny();const bytes=await readBoundedBody(req,4096);return json(await envelope.reportPreview(proof,JSON.parse(new TextDecoder('utf-8',{fatal:true}).decode(bytes)),c));}
   await requireEmptyBody(req);
   if(op==='read_envelope')return binary(await envelope.read(proof,c),KEY_ENVELOPE_LIMIT);
   if(op==='read_workspace_key'){
    if(!envelope.readWorkspaceKey)return json({error:'workspace_key_release_unavailable'},404);
    try{return binary(await envelope.readWorkspaceKey(proof,c),4100);}catch(e){return json({error:e instanceof Error&&e.message==='workspace_key_not_released'?e.message:'join_r2_unavailable'},403);}
   }
   if(op==='read_manifest')return json(await chunks.readManifest(proof,c));
   return binary(await chunks.readChunk(proof,c),CHUNK_BYTES);
  }catch{return json({error:'join_r2_unavailable'},403);}
 };
}
