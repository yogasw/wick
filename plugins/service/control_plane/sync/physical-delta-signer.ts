// Scoped signatures only. Reuse the already-pinned P-256 receipt key with a
// disjoint domain; never expose generic signing or private key to Gate.
import {physicalHex,physicalSignature,physicalSignatureText} from './physical-delta-policy.ts';
import {parsePhysicalManifest} from './physical-delta-authority.ts';
const deny=()=>Error('physical_delta_receipt_denied');
const enc=new TextEncoder();
const prefix='wick/physical-delta-receipt/v1\0';
const baselinePrefix='wick/snapshot-chunk-receipt/v1\0';
async function privateKey(raw:unknown){
  if(typeof raw!=='string'||raw.length>4096)throw deny();
  const jwk=JSON.parse(raw);
  if(jwk.kty!=='EC'||jwk.crv!=='P-256'||![jwk.x,jwk.y,jwk.d].every(x=>typeof x==='string'&&/^[A-Za-z0-9_-]{43}$/u.test(x)))throw deny();
  return jwk;
}
async function validateBody(body:string){
  if(typeof body!=='string'||body.length>4096)throw deny();
  const a=JSON.parse(body);
  if(!Array.isArray(a)||a.length!==15||JSON.stringify(a)!==body||a[0]!=='wick-physical-delta-receipt-v1')throw deny();
  const m={workspace:a[2],sender:a[3],receiver:a[4],dataset:a[5],keyId:a[6],keyEpoch:a[7],graphId:a[8],rootReceiptSHA256:a[10],policyEpoch:a[9],generation:a[12],previousReceiptSHA256:a[11],cipherBytes:a[13],cipherSHA256:a[14]};
  parsePhysicalManifest(JSON.stringify(m));
  if(await physicalHex(JSON.stringify(m))!==a[1])throw deny();
}
function derRaw(signature:unknown):Uint8Array {
  if(typeof signature!=='string'||signature.length>128||!/^[A-Za-z0-9+/]+={0,2}$/u.test(signature))throw deny();
  const b=Uint8Array.from(atob(signature),c=>c.charCodeAt(0));
  if(b.length<8||b.length>72||b[0]!==0x30||b[1]!==b.length-2||btoa(String.fromCharCode(...b))!==signature)throw deny();
  let i=2;
  const integer=()=>{
    if(b[i++]!==2)throw deny();
    const size=b[i++],v=b.subarray(i,i+size);i+=size;
    if(size<1||size>33||v.length!==size||(v[0]&128)!==0||(size>1&&v[0]===0&&(v[1]&128)===0))throw deny();
    const mag=v[0]===0?v.subarray(1):v;
    if(mag.length>32)throw deny();
    const raw=new Uint8Array(32);raw.set(mag,32-mag.length);return raw;
  };
  const r=integer(),s=integer(),out=new Uint8Array(64);
  if(i!==b.length)throw deny();out.set(r);out.set(s,32);return out;
}
async function publicFrom(raw:unknown) {
  const {kty,crv,x,y}=await privateKey(raw);
  return crypto.subtle.importKey('jwk',{kty,crv,x,y},{name:'ECDSA',namedCurve:'P-256'},false,['verify']);
}
export async function signPhysicalReceipt(body:string,jwk:unknown){
  await validateBody(body);
  const key=await crypto.subtle.importKey('jwk',await privateKey(jwk),{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  const sig=new Uint8Array(await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,enc.encode(prefix+body)));
  if(sig.length!==64)throw deny();
  return physicalSignatureText(sig);
}
export async function verifyPhysicalReceipt(body:string,signature:unknown,jwk:unknown){
  try{await validateBody(body);return crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},await publicFrom(jwk),physicalSignature(signature),enc.encode(prefix+body));}catch{return false;}
}
export async function verifyHistoricalPhysicalRoot(receipt:unknown,jwk:unknown){
  try {
    if(!receipt||typeof receipt!=='object'||Object.keys(receipt).length!==2)throw deny();
    const {claims,signature}=receipt as {claims:unknown[],signature:unknown};
    if(!Array.isArray(claims)||claims.length!==16||claims[0]!=='wick-chunk-receipt-v1'||claims[9]!==1||claims[10]!==0||
      !Number.isSafeInteger(claims[14])||!Number.isSafeInteger(claims[15])||Number(claims[15])<=Number(claims[14])||Number(claims[15])-Number(claims[14])>900)throw deny();
    return crypto.subtle.verify({name:'ECDSA',hash:'SHA-256'},await publicFrom(jwk),derRaw(signature),enc.encode(baselinePrefix+JSON.stringify(claims)));
  }catch{return false;}
}
