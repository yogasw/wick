import { CipherSuite, HkdfSha256, Aes256Gcm } from "@hpke/core";
import { XWing } from "@hpke/hybridkem-x-wing";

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
  async fetch(req) {
    const vector = await req.json();
    const privateKey = await kem.deserializePrivateKey(decode(vector.Secret));
    const wrongKey = await kem.deserializePrivateKey(decode(vector.OtherSecret));
    const publicKey = await kem.deserializePublicKey(decode(vector.Public));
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
    return Response.json({ ...vector, kemId: kem.id, encSize: kem.encSize, privateKeySize: kem.privateKeySize });
  },
};
