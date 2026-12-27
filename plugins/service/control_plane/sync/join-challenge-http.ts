// Bounded proof-v1 machine adapter. The authority independently checks exact
// current join claim, enrolled source/recipient and challenge scope.
import {unbase64,json,readBoundedBody,requireEmptyBody} from './private-device-http.ts';
import type {SourceChallenge,RecipientChallenge} from './recovery-possession.ts';
export interface JoinChallengeRPC {challengeSource(workspace:string,actor:string,c:unknown):
    Promise<SourceChallenge|null|unknown>;
    pollSuccessor?(workspace:string,actor:string,ticket:string,c:unknown):Promise<unknown>;
    challengeRecipient(workspace:string,actor:string,c:unknown,reference?:string):
    Promise<RecipientChallenge|null|unknown>;
    offerChallenge(workspace:string,actor:string,raw:string,c:unknown):Promise<boolean>;
    answerChallenge(workspace:string,actor:string,raw:string,c:unknown):Promise<boolean>}
const id=/^[A-Za-z0-9_-]{1,64}$/u,hash=/^[a-f0-9]{64}$/u,deny=()=>Error('join_challenge_denied');
const sha=async(b:Uint8Array)=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',b)),x=>x.toString(16).padStart(2,'0')).join('');
export function privateJoinChallengeHTTP(endpoint:string,workspace:string,authority:JoinChallengeRPC,allowSuccessor=false){
 const base=new URL(endpoint);if(base.protocol!=='https:'||base.username||base.password||base.search||base.hash||base.pathname!=='/v1/database-join'||!id.test(workspace))throw deny();
 return async(req:Request)=>{try{
  const op=req.url.startsWith(base.href+'/')?req.url.slice(base.href.length+1):'';
  if(!['source','recipient','offer','answer','successor'].includes(op)||req.method!=='POST'||
    req.url!==base.href+'/'+op)return json({error:'not_found'},404);
  const raw=unbase64(req.headers.get('Wick-Join-Intent')??'',2048),c=JSON.parse(unbase64(req.headers.get('Wick-Join-Credential')??'',4096)),i=JSON.parse(raw);
  if(!i||raw!==JSON.stringify({action:'join_challenge_'+op,workspace,actor_node:i.actor_node,reference:i.reference})||typeof i.actor_node!=='string'||!id.test(i.actor_node)||!c||typeof c!=='object'||Object.keys(c).length!==4||!['nodeId','token','sequence','proof'].every(k=>Object.hasOwn(c,k))||c.nodeId!==i.actor_node||typeof c.token!=='string'||!Number.isSafeInteger(c.sequence)||c.sequence<1||typeof c.proof!=='string'||c.proof.length!==86)throw deny();
  if (op === 'successor') {
    if (
      !allowSuccessor ||
      typeof authority.pollSuccessor !== 'function' ||
      typeof i.reference !== 'string' ||
      !/^[A-Za-z0-9_-]{43}$/u.test(i.reference)
    )
      throw deny()
    await requireEmptyBody(req)
    return json({
      successor: (await authority.pollSuccessor(workspace, i.actor_node, i.reference, c)) ?? null,
    })
  }
  if (op === 'source' || op === 'recipient') {
    if (
      i.reference !== 'next' &&
      (!allowSuccessor ||
        op !== 'recipient' ||
        typeof i.reference !== 'string' ||
        !/^[A-Za-z0-9_-]{43}$/u.test(i.reference))
    )
      throw deny()
    await requireEmptyBody(req)
    const result =
      op === 'source'
        ? await authority.challengeSource(workspace, i.actor_node, c)
        : await authority.challengeRecipient(workspace, i.actor_node, c, i.reference)
    return json({ challenge: result ?? null })
  }
  if(typeof i.reference!=='string'||!hash.test(i.reference)||req.headers.get('content-type')!=='application/json')throw deny();const body=await readBoundedBody(req,op==='offer'?8192:4096);if(await sha(body)!==i.reference)throw deny();const text=new TextDecoder('utf-8',{fatal:true}).decode(body);const ok=op==='offer'?await authority.offerChallenge(workspace,i.actor_node,text,c):await authority.answerChallenge(workspace,i.actor_node,text,c);if(ok!==true)throw deny();return json({accepted:true});
 }catch{return json({error:'join_challenge_unavailable'},403)}};
}
