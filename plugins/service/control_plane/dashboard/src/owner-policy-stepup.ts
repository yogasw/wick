import {parseRebaselineOwnerRef} from './rebaseline-status.ts';
import {validJoinRestoreIntent} from '../../sync/join-restore-intent.ts';
import type { OwnerRequestOptions, JoinPasskey } from './owner-client.ts';
type PolicyKind = 'chunk'|'envelope'|'baseline'|'setup'|'logical-mapping'|'kms-register'|'kms-unlock'|'kms-manual'|'physical'|'rebaseline'|'rebaseline-continuation';
type AuthenticatorCredential = PublicKeyCredential & {response:AuthenticatorAssertionResponse};
interface PasskeyOptions extends OwnerRequestOptions {
 getCredential?: (options: CredentialRequestOptions)=>Promise<Credential|null>;
 hostname?: string;
 onCommitStarted?: ()=>void;
}
const nativeCredential = (options: CredentialRequestOptions)=>navigator.credentials.get(options);
const isAssertionCredential = (credential: Credential|null): credential is AuthenticatorCredential =>
 credential?.type==='public-key' && 'rawId' in credential && 'response' in credential;
// Reusable UI helper; intentionally unmounted. The page must first show the
// exact policy and ask the owner to approve it. No enrollment or silent retry.
const decode=(s:unknown)=>{
  if(typeof s!=='string'||!/^[A-Za-z0-9_-]+$/.test(s))throw new Error('invalid_challenge')
  const bytes=Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0))
  if(encode(bytes)!==s)throw new Error('invalid_challenge')
  return bytes
}
const encode=(input: BufferSource)=>btoa(String.fromCharCode(...(input instanceof ArrayBuffer ? new Uint8Array(input) : new Uint8Array(input.buffer,input.byteOffset,input.byteLength)))).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'')
const exact=(x:unknown,keys:readonly string[])=>x&&typeof x==='object'&&!Array.isArray(x)&&Object.keys(x).length===keys.length&&keys.every(k=>Object.hasOwn(x,k))
export async function approveOwnerPolicy(kind:PolicyKind,proposal:unknown,{signal,request=fetch,getCredential=
    nativeCredential,hostname=globalThis.location?.hostname,onCommitStarted}:PasskeyOptions={}){
  if(!['chunk','envelope','baseline','setup','logical-mapping','kms-register','kms-unlock','kms-manual','physical',
    'rebaseline','rebaseline-continuation'].includes(kind)||!hostname)throw new Error('invalid_policy')
  // Keep the exact proposal across the asynchronous native prompt.
  const frozen=(kind==='rebaseline'||kind==='rebaseline-continuation')?parseRebaselineOwnerRef(proposal):JSON.parse(JSON.stringify(proposal));
  if((kind==='rebaseline'||kind==='rebaseline-continuation')&&!frozen)throw new Error('invalid_policy')
  async function post(path:string,body:unknown){
    const r=await request(path,{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify(body),signal})
    if(!r.ok){let code='';try{code=(await r.json()).error}catch{};throw new Error(code==='owner_reauth'?'owner_reauth':r.status===403?'owner_stepup_denied':'owner_stepup_unavailable')}
    return r.json()
  }
  const options=await post('/v1/owner/policy/challenge',{kind,proposal:frozen})
  if(!exact(options,['challenge','rpId','allowCredentials','userVerification','timeout'])||
    !/^[A-Za-z0-9_-]{43}$/.test(options.challenge)||options.rpId!==hostname||options.userVerification!=='required'||options.timeout!==45000||
    !Array.isArray(options.allowCredentials)||options.allowCredentials.length!==1||
    !exact(options.allowCredentials[0],['type','id'])||options.allowCredentials[0].type!=='public-key')throw new Error('invalid_challenge')
  const challenge=decode(options.challenge),id=decode(options.allowCredentials[0].id)
  if(challenge.length!==32||id.length<1||id.length>1024)throw new Error('invalid_challenge')
  const credential=await getCredential({publicKey:{challenge,rpId:hostname,allowCredentials:[{type:'public-key',id}],userVerification:'required',timeout:options.timeout},signal})
  if(signal?.aborted||!isAssertionCredential(credential)||encode(credential.rawId)!==options.allowCredentials[0].id||!credential.response)throw new Error('owner_stepup_cancelled')
  const {clientDataJSON,authenticatorData,signature,userHandle}=credential.response
  const assertion={credentialId:encode(credential.rawId),clientDataJSON:encode(clientDataJSON),authenticatorData:encode(authenticatorData),signature:encode(signature),userHandle:userHandle===null?null:encode(userHandle)}
  onCommitStarted?.();
  const result=await post('/v1/owner/policy/commit',{kind,proposal:frozen,assertion})
  if(kind==='rebaseline-continuation'){
    if(!exact(result,['status','operationId','preparationSHA256','proposalSHA256','continuationGrantSHA256','targetSchemaSHA256','expiresAt'])||
      result.status!=='approved'||result.operationId!==frozen.operationId||result.proposalSHA256!==frozen.proposalSHA256||
      ![result.preparationSHA256,result.continuationGrantSHA256,result.targetSchemaSHA256].every(x=>typeof x==='string'&&/^[a-f0-9]{64}$/.test(x))||
      !Number.isSafeInteger(result.expiresAt)||result.expiresAt<=0)throw new Error('invalid_receipt');
    return result;
  }
  if(kind==='rebaseline'){
    if(!exact(result,['status','operationId','proposalSHA256'])||result.status!=='approved'||
      result.operationId!==frozen.operationId||result.proposalSHA256!==frozen.proposalSHA256)throw new Error('invalid_receipt');
      return result;
  }
  if(kind==='physical'){
    if(!exact(result,['status','proposalSHA256'])||result.status!=='approved'||!/^[a-f0-9]{64}$/.test(result.proposalSHA256))throw new Error('invalid_receipt');return result;
  }
  if(kind==='setup'){
    if(!exact(result,['envelopeApproved','scopeApproved','signed','blocked','approval'])||typeof result.envelopeApproved!=='boolean'||typeof result.scopeApproved!=='boolean'||typeof result.blocked!=='boolean'||!['none','active','expired'].includes(result.approval)||(result.scopeApproved&&!result.envelopeApproved)||(result.signed!==null&&!result.scopeApproved))throw new Error('invalid_receipt');
    return result;
  }
  if(kind==='logical-mapping'){
    if(!exact(result,['approval','signature','grantPublicDER','recoveryPublic'])||JSON.stringify(result.approval)!==JSON.stringify(frozen.approval)||result.grantPublicDER!==frozen.grantPublicDER||result.recoveryPublic!==frozen.recoveryPublic||typeof result.signature!=='string'||!/^[A-Za-z0-9_-]{86}$/.test(result.signature))throw new Error('invalid_receipt');return result;
  }
  if(kind==='baseline'){
    if(!exact(result,['trust','policy','owner_public_der'])||typeof result.trust!=='string'||result.trust.length>8192||typeof result.policy!=='string'||result.policy.length>8192||typeof result.owner_public_der!=='string'||result.owner_public_der.length>1024||!/^[A-Za-z0-9+/]+={0,2}$/.test(result.owner_public_der))throw new Error('invalid_receipt')
    const t=JSON.parse(result.trust),p=JSON.parse(result.policy)
    if(!exact(t,['trust','signature'])||!exact(p,['policy','signature'])||typeof t.signature!=='string'||typeof p.signature!=='string')throw new Error('invalid_receipt')
    return result
  }
  if(kind==='kms-manual'){
    if(!exact(result,['approved'])||typeof result.approved!=='boolean')throw new Error('invalid_receipt');
    return result;
  }
  const field=kind==='kms-register'?'generation':kind==='chunk'?'epoch':'revision';
  const expected=kind==='kms-register'?frozen.expectedGeneration:kind==='chunk'?frozen.expectedEpoch:frozen.expectedRevision
  if(!exact(result,[field])||!Number.isSafeInteger(expected)||result[field]!==expected+1)throw new Error('invalid_receipt')
  return result
}

// Join challenge is intentionally separate from mapping/setup approvals.
// The source and label are fixed before prompting; the pending ticket is
// not accepted by Gate until the private owner approval is consumed.
export async function authorizeJoinPasskey(label:string,sourceNode:string,{signal,request=fetch,getCredential=nativeCredential,hostname=globalThis.location?.hostname}:PasskeyOptions={}):Promise<JoinPasskey>{
  if(!hostname||typeof label!=='string'||typeof sourceNode!=='string')throw new Error('invalid_policy');
  const r=await request('/v1/pairings/challenge',{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify({label,sourceNode}),signal});
  if(!r.ok){let code='';try{code=(await r.json()).error}catch{};throw Object.assign(new Error(code||'join_passkey_unavailable'),{code:code||'join_passkey_unavailable'});}
  // A browser clock may be behind or ahead of the Gate. Validate the server-issued
  // lifetime, not wall-clock equality. Gate still enforces the exact expiry.
  const challenge=await r.json(),options=challenge?.options;
  if(!exact(challenge,['ticket','issuedAt','expiresAt','nonce','options'])||!/^[-_A-Za-z0-9]{43}$/.test(challenge.ticket)||!/^[-_A-Za-z0-9]{43}$/.test(challenge.nonce)||!Number.isSafeInteger(challenge.issuedAt)||challenge.issuedAt<=0||!Number.isSafeInteger(challenge.expiresAt)||challenge.expiresAt-challenge.issuedAt!==300000||
    !exact(options,['challenge','rpId','allowCredentials','userVerification','timeout'])||options.rpId!==hostname||options.userVerification!=='required'||options.timeout!==45000||!Array.isArray(options.allowCredentials)||options.allowCredentials.length!==1||!exact(options.allowCredentials[0],['type','id'])||options.allowCredentials[0].type!=='public-key')throw new Error('invalid_challenge');
  const bytes=decode(options.challenge),id=decode(options.allowCredentials[0].id);
  if(bytes.length!==32||id.length<1||id.length>1024)throw new Error('invalid_challenge');
  const credential=await getCredential({publicKey:{challenge:bytes,rpId:hostname,allowCredentials:[{type:'public-key',id}],userVerification:'required',timeout:options.timeout},signal});
  if(signal?.aborted||!isAssertionCredential(credential)||encode(credential.rawId)!==options.allowCredentials[0].id||!credential.response)throw new Error('owner_stepup_cancelled');
  const {clientDataJSON,authenticatorData,signature,userHandle}=credential.response;
  return {ticket:challenge.ticket,expiresAt:challenge.expiresAt,nonce:challenge.nonce,assertion:{credentialId:encode(credential.rawId),clientDataJSON:encode(clientDataJSON),authenticatorData:encode(authenticatorData),signature:encode(signature),userHandle:userHandle===null?null:encode(userHandle)}};
}

// Reauthorize only the existing retained recipient; no new token or enrollment.
export async function resumeOwnerJoin(recipientNode:string,{signal,request=fetch,getCredential=nativeCredential,hostname=globalThis.location?.hostname}:PasskeyOptions={}){
 if(!hostname||typeof recipientNode!=='string'||!/^[A-Za-z0-9_-]{1,64}$/.test(recipientNode))throw new Error('invalid_policy');
 async function post(path:string,body:unknown){
  const r=await request(path,{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify(body),signal});
  if(!r.ok){let code='';try{code=(await r.json()).error}catch{};throw new Error(code||'join_resume_unavailable');}
  return r.json();
 }
 const c=await post('/v1/pairings/challenge',{resumeNode:recipientNode}),o=c?.options;
 if(!exact(c,['issuedAt','expiresAt','nonce','options'])||!Number.isSafeInteger(c.issuedAt)||c.issuedAt<=0||!Number.isSafeInteger(c.expiresAt)||c.expiresAt-c.issuedAt!==300000||!/^[-_A-Za-z0-9]{43}$/.test(c.nonce)||!exact(o,['challenge','rpId','allowCredentials','userVerification','timeout'])||o.rpId!==hostname||o.userVerification!=='required'||o.timeout!==45000||!Array.isArray(o.allowCredentials)||o.allowCredentials.length!==1||!exact(o.allowCredentials[0],['type','id'])||o.allowCredentials[0].type!=='public-key')throw new Error('invalid_challenge');
 const challenge=decode(o.challenge),id=decode(o.allowCredentials[0].id);
 if(challenge.length!==32||id.length<1||id.length>1024)throw new Error('invalid_challenge');
 const credential=await getCredential({publicKey:{challenge,rpId:hostname,allowCredentials:[{type:'public-key',id}],userVerification:'required',timeout:o.timeout},signal});
 if(signal?.aborted||!isAssertionCredential(credential)||encode(credential.rawId)!==o.allowCredentials[0].id||!credential.response)throw new Error('owner_stepup_cancelled');
 const {clientDataJSON,authenticatorData,signature,userHandle}=credential.response;
 const result=await post('/v1/pairings',{mode:'resume',resumeNode:recipientNode,expiresAt:c.expiresAt,nonce:c.nonce,assertion:{credentialId:encode(credential.rawId),clientDataJSON:encode(clientDataJSON),authenticatorData:encode(authenticatorData),signature:encode(signature),userHandle:userHandle===null?null:encode(userHandle)}});
 if(!exact(result,['status','nodeId'])||result.status!=='awaiting-recovery-proof'||result.nodeId!==recipientNode)throw new Error('invalid_response');
 return result;
}

export async function approveSuccessorJoin(
  recipientNode: string,
  expected: { manifestDigest: string;
      receiptDigest: string;
      keyEpoch: number },
  {
    signal,
    request = fetch,
    getCredential = nativeCredential,
    hostname = globalThis.location?.hostname,
    onCommitStarted,
  }: PasskeyOptions = {},
) {
  if (
    !hostname ||
    typeof recipientNode !== 'string' ||
    !/^[A-Za-z0-9_-]{1,64}$/.test(recipientNode)
  )
    throw new Error('invalid_policy')
  async function post(path: string, body: unknown) {
    const r = await request(path, {
      method: 'POST',
      credentials: 'same-origin',
      redirect: 'error',
      cache: 'no-store',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(body),
      signal,
    })
    if (!r.ok) {
      let code = ''
      try {
        code = (await r.json()).error
      } catch {}
      throw new Error(code || 'join_resume_unavailable')
    }
    return r.json()
  }
  const c = await post('/v1/pairings/challenge', { successorNode: recipientNode }),
    o = c?.options
  if (
    exact(c, ['status', 'nodeId']) &&
    c.status === 'awaiting-recovery-proof' &&
    c.nodeId === recipientNode
  )
    return c
  if (
    !exact(c, [
      'issuedAt',
      'expiresAt',
      'nonce',
      'options',
      'manifestDigest',
      'receiptDigest',
      'keyEpoch',
      'restoreExpiresAt',
    ]) ||
    !Number.isSafeInteger(c.issuedAt) ||
    c.issuedAt <= 0 ||
    !Number.isSafeInteger(c.expiresAt) ||
    c.expiresAt <= c.issuedAt ||
    c.expiresAt - c.issuedAt > 300000 ||
    c.manifestDigest !== expected.manifestDigest ||
    c.receiptDigest !== expected.receiptDigest ||
    c.keyEpoch !== expected.keyEpoch ||
    !Number.isSafeInteger(c.restoreExpiresAt) ||
    c.restoreExpiresAt <= c.expiresAt ||
    c.restoreExpiresAt - c.issuedAt > 4 * 60 * 60_000 ||
    !/^[-_A-Za-z0-9]{43}$/.test(c.nonce) ||
    !exact(o, ['challenge', 'rpId', 'allowCredentials', 'userVerification', 'timeout']) ||
    o.rpId !== hostname ||
    o.userVerification !== 'required' ||
    o.timeout !== 45000 ||
    !Array.isArray(o.allowCredentials) ||
    o.allowCredentials.length !== 1 ||
    !exact(o.allowCredentials[0], ['type', 'id']) ||
    o.allowCredentials[0].type !== 'public-key'
  )
    throw new Error('invalid_challenge')
  const challenge = decode(o.challenge),
    id = decode(o.allowCredentials[0].id)
  if (challenge.length !== 32 || id.length < 1 || id.length > 1024)
    throw new Error('invalid_challenge')
  const credential = await getCredential({
    publicKey: {
      challenge,
      rpId: hostname,
      allowCredentials: [{ type: 'public-key', id }],
      userVerification: 'required',
      timeout: o.timeout,
    },
    signal,
  })
  if (
    signal?.aborted ||
    !isAssertionCredential(credential) ||
    encode(credential.rawId) !== o.allowCredentials[0].id ||
    !credential.response
  )
    throw new Error('owner_stepup_cancelled')
  const { clientDataJSON, authenticatorData, signature, userHandle } = credential.response
  onCommitStarted?.()
  const result = await post('/v1/pairings', {
    mode: 'successor',
    successorNode: recipientNode,
    expiresAt: c.expiresAt,
    nonce: c.nonce,
    assertion: {
      credentialId: encode(credential.rawId),
      clientDataJSON: encode(clientDataJSON),
      authenticatorData: encode(authenticatorData),
      signature: encode(signature),
      userHandle: userHandle === null ? null : encode(userHandle),
    },
  })
  if (
    !exact(result, ['status', 'nodeId']) ||
    result.status !== 'awaiting-recovery-proof' ||
    result.nodeId !== recipientNode
  )
    throw new Error('invalid_response')
  return result
}
// Purpose-bound continuation of an already paired device. A fresh token
// or a logout is not involved. The caller must show the exact source and
// target and explain that a full encrypted source snapshot is being read.
export async function approveJoinR2Restore(recipientNode:string,sourceNode:string,{signal,request=fetch,getCredential=nativeCredential,hostname=globalThis.location?.hostname}:PasskeyOptions={}){
 const id=/^[A-Za-z0-9_-]{1,64}$/;
 if(!hostname||!id.test(recipientNode)||!id.test(sourceNode)||recipientNode===sourceNode)throw new Error('invalid_policy');
 async function post(path:string,body:unknown){
  const r=await request(path,{method:'POST',credentials:'same-origin',redirect:'error',cache:'no-store',headers:{'content-type':'application/json'},body:JSON.stringify(body),signal});
  if(!r.ok)throw new Error('join_r2_unavailable');
  return r.json();
 }
 const c=await post('/v1/join-r2/challenge',{recipientNode}),o=c?.options,i=c?.intent;
 if(!exact(c,['issuedAt','expiresAt','nonce','options','intent'])||!Number.isSafeInteger(c.issuedAt)||c.issuedAt<=0||!Number.isSafeInteger(c.expiresAt)||c.expiresAt-c.issuedAt!==14400000||!/^[A-Za-z0-9_-]{43}$/.test(c.nonce)||
    !validJoinRestoreIntent(i,i?.workspace,i?.graphId,c.issuedAt)||i.sourceNode!==sourceNode||i.recipientNode!==recipientNode||i.expiresAt!==c.expiresAt||i.dataset!=='all'||
    !exact(o,['challenge','rpId','allowCredentials','userVerification','timeout'])||o.rpId!==hostname||o.userVerification!=='required'||o.timeout!==45000||!Array.isArray(o.allowCredentials)||o.allowCredentials.length!==1||!exact(o.allowCredentials[0],['type','id'])||o.allowCredentials[0].type!=='public-key')throw new Error('invalid_challenge');
 const challenge=decode(o.challenge),credentialId=decode(o.allowCredentials[0].id);
 if(challenge.length!==32||credentialId.length<1||credentialId.length>1024)throw new Error('invalid_challenge');
 const credential=await getCredential({publicKey:{challenge,rpId:hostname,allowCredentials:[{type:'public-key',id:credentialId}],userVerification:'required',timeout:o.timeout},signal});
 if(signal?.aborted||!isAssertionCredential(credential)||encode(credential.rawId)!==o.allowCredentials[0].id||!credential.response)throw new Error('owner_stepup_cancelled');
 const {clientDataJSON,authenticatorData,signature,userHandle}=credential.response;
 const result=await post('/v1/join-r2/approve',{recipientNode,expiresAt:c.expiresAt,nonce:c.nonce,assertion:{credentialId:encode(credential.rawId),clientDataJSON:encode(clientDataJSON),authenticatorData:encode(authenticatorData),signature:encode(signature),userHandle:userHandle===null?null:encode(userHandle)}});
 if(!exact(result,['status','nodeId'])||result.status!=='restore-approved'||result.nodeId!==recipientNode)throw new Error('invalid_response');
 return result;
}
