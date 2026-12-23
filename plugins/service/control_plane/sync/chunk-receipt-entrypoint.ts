import {WorkerEntrypoint} from "cloudflare:workers";
import {signChunkClaims} from "./chunk-receipt-signer.ts";
interface Env {CHUNK_RECEIPT_PRIVATE_JWK?:string}
export class ChunkReceiptSigner extends WorkerEntrypoint<Env>{
  async signClaims(claims:readonly (string|number)[]){
    try{
      if(!this.env.CHUNK_RECEIPT_PRIVATE_JWK)throw Error("unconfigured");
      const key=await crypto.subtle.importKey("jwk",JSON.parse(this.env.CHUNK_RECEIPT_PRIVATE_JWK),{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
      return await signChunkClaims(claims,key);
    }catch{throw Error("chunk_receipt_signer_refused");}
  }
}
