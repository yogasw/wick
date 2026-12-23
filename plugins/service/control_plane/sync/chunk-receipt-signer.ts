// Dedicated P-256 signer for committed-chunk receipt proposals. The only
// holder of this private RPC capability must be the trusted progress DO.
// Never provision the key in Gate, storage or a device.
import {CHUNK_AGGREGATE_LIMIT} from "./bounded-chunk.ts";
const prefix="wick/snapshot-chunk-receipt/v1\0";
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const sha=/^[0-9a-f]{64}$/u;
const enc=new TextEncoder();
function integer(bytes:Uint8Array):Uint8Array {
  let i=0;while(i<bytes.length-1&&bytes[i]===0)i++;
  const magnitude=bytes.subarray(i);
  return Uint8Array.from([2,magnitude.length+((magnitude[0]&128)?1:0),...((magnitude[0]&128)?[0]:[]),...magnitude]);
}
export async function signChunkClaims(claims:readonly (string|number)[],key:CryptoKey,now=Math.floor(Date.now()/1000)){
  if(!Array.isArray(claims)||claims.length!==16||claims[0]!=="wick-chunk-receipt-v1"||
      key.type!=="private"||key.algorithm.name!=="ECDSA"||(key.algorithm as {namedCurve?:string}).namedCurve!=="P-256"||
      ![claims[1],claims[13]].every(x=>typeof x==="string"&&sha.test(x))||
      !claims.slice(2,8).every(x=>typeof x==="string"&&id.test(x))||
      !claims.slice(8,13).every(x=>Number.isSafeInteger(x)&&Number(x)>=0)||
      Number(claims[8])<1||Number(claims[8])>0xffffffff||Number(claims[9])<1||
      Number(claims[10])!==Number(claims[9])-1||Number(claims[11])<1||Number(claims[12])<=Number(claims[11])||
      Number(claims[12])>CHUNK_AGGREGATE_LIMIT||Number(claims[12])>Number(claims[11])+Math.floor(Number(claims[11])/50)+1024||!Number.isSafeInteger(claims[14])||!Number.isSafeInteger(claims[15])||
      Number(claims[14])>now+5||Number(claims[14])<now-60||Number(claims[15])<=now||
      Number(claims[15])-Number(claims[14])>900)throw Error("chunk_receipt_signer_refused");
  const raw=new Uint8Array(await crypto.subtle.sign({name:"ECDSA",hash:"SHA-256"},key,enc.encode(prefix+JSON.stringify(claims))));
  if(raw.length!==64)throw Error("chunk_receipt_signer_format");
  const r=integer(raw.subarray(0,32)),s=integer(raw.subarray(32));
  const der=Uint8Array.from([0x30,r.length+s.length,...r,...s]);
  return btoa(String.fromCharCode(...der));
}
