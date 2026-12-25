import { CipherSuite, HkdfSha256, Aes256Gcm } from "@hpke/core";
import { XWing } from "@hpke/hybridkem-x-wing";
import {rewrapWorkspaceCiphertext} from "../workspace-recovery-rewrap.ts";

const decode = (value) => Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
const encode = (value) => btoa(String.fromCharCode(...new Uint8Array(value)));
const utf8 = (value) => new TextEncoder().encode(value);
const kem = new XWing();
const suite = new CipherSuite({ kem, kdf: new HkdfSha256(), aead: new Aes256Gcm() });

async function open(key, context, blob) {
  return suite.open({ recipientKey: key, info: utf8(context), enc: blob.slice(0, kem.encSize) }, blob.slice(kem.encSize));
}

async function rejected(fn) {
  try { await fn(); } catch { return; }
  throw new Error("non-matching fixture accepted");
}

export default {
  async fetch(req,env) {
    const vector = await req.json();
    const privateKey = await kem.deserializePrivateKey(decode(vector.Secret));
    const wrongKey = await kem.deserializePrivateKey(decode(vector.OtherSecret));
    const publicKey = await kem.deserializePublicKey(decode(vector.OtherPublic));
    for (const item of vector.Bundles) {
      const blob = decode(item.Blob);
      if (encode(await open(privateKey, item.Context, blob)) !== item.Payload) throw new Error("fixture mismatch");
      const wrongContext = item.Context.endsWith("exchange/deployment-key/v1") ? "wick/deployment-key/v1" : "wick/secure-exchange/deployment-key/v1";
      await rejected(() => open(privateKey, wrongContext, blob));
      await rejected(() => open(wrongKey, item.Context, blob));
      const tampered = blob.slice();
      tampered[tampered.length - 1] ^= 1;
      await rejected(() => open(privateKey, item.Context, tampered));
      const { enc, ct } = await suite.seal({ recipientPublicKey: publicKey, info: utf8(item.Context) }, decode(item.Payload));
      const joined = new Uint8Array(enc.byteLength + ct.byteLength);
      joined.set(new Uint8Array(enc));
      joined.set(new Uint8Array(ct), enc.byteLength);
      item.Blob = encode(joined);
    }
    // Exercise the existing Go keyset wire and exact original scope, not
    // a second RKMS-specific backup encoding. Only the HPKE ciphertext
    // payload is rewrapped. The synthetic source key is never supplied.
    const domain="wick/control-plane/chunk-keyset-wrap/v1\u0000";
    const context=s=>domain+"recipient\u0000"+JSON.stringify([domain,s.Workspace,s.Dataset,s.Sender,s.Receiver,s.KeyID,s.KeyEpoch,s.RecoveryFingerprint]);
    const r=vector.R2;
    const backup=decode(r.Ciphertext),envelope=decode(r.KeysetWire);
    if(encode(utf8(context(r.KMScope)))!==r.KMSInfo||encode(utf8(context(r.TargetScope)))!==r.TargetInfo)throw Error("R2 context mismatch between Go and Worker");
    await env.FIXTURE_R2.put('snapshot',backup,{onlyIf:new Headers({'If-None-Match':'*'})});
    await env.FIXTURE_R2.put('escrow',envelope,{onlyIf:new Headers({'If-None-Match':'*'})});
    const retained=new Uint8Array(await (await env.FIXTURE_R2.get('escrow')).arrayBuffer());
    const digest=Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",retained)),v=>v.toString(16).padStart(2,"0")).join("");
    const nativeScope=(s,purpose)=>({purpose,workspace:s.Workspace,dataset:s.Dataset,sender:s.Sender,receiver:s.Receiver,keyId:s.KeyID,keyEpoch:s.KeyEpoch,recoveryFingerprint:s.RecoveryFingerprint,envelopeSHA256:digest});
    const ws=nativeScope(r.KMScope,"workspace-recovery"),target=nativeScope(r.TargetScope,"snapshot");
    const seed=decode(vector.Secret),other=decode(vector.OtherSecret);
    const keyPair=await kem.generateKeyPairDerand(seed);
    const publicPin=new Uint8Array(await kem.serializePublicKey(keyPair.publicKey));
    try{
      await rejected(()=>rewrapWorkspaceCiphertext(ws,retained,other,publicPin,target,decode(vector.OtherPublic)));
      await rejected(()=>rewrapWorkspaceCiphertext({...ws,keyEpoch:ws.keyEpoch+1},retained,seed,publicPin,target,decode(vector.OtherPublic)));
      const tampered=retained.slice();tampered[tampered.length-1]^=1;
      await rejected(()=>rewrapWorkspaceCiphertext(ws,tampered,seed,publicPin,target,decode(vector.OtherPublic)));
      const result=await rewrapWorkspaceCiphertext(ws,retained,seed,publicPin,target,decode(vector.OtherPublic));
      r.RecipientWire=encode(result);
    }finally{seed.fill(0);other.fill(0);}
    const original=new Uint8Array(await (await env.FIXTURE_R2.get('snapshot')).arrayBuffer());
    if(encode(original)!==r.Ciphertext)throw Error('immutable snapshot changed');
    r.Ciphertext=encode(original);
    return Response.json({ ...vector, kemId: kem.id, encSize: kem.encSize, privateKeySize: kem.privateKeySize });
  },
};
