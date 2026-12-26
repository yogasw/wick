import {WorkerEntrypoint} from "cloudflare:workers";
import {signPhysicalReceipt,verifyPhysicalReceipt,verifyHistoricalPhysicalRoot} from "./physical-delta-signer.ts";
import {signChunkClaims} from "./chunk-receipt-signer.ts";
interface Env {CHUNK_RECEIPT_PRIVATE_JWK?:string; PHYSICAL_DELTA_ENABLED?:string}
export class ChunkReceiptSigner extends WorkerEntrypoint<Env>{
  async signClaims(claims:readonly (string|number)[]){
    try{
      if(!this.env.CHUNK_RECEIPT_PRIVATE_JWK)throw Error("unconfigured");
      const key=await crypto.subtle.importKey("jwk",JSON.parse(this.env.CHUNK_RECEIPT_PRIVATE_JWK),{name:"ECDSA",namedCurve:"P-256"},false,["sign"]);
      return await signChunkClaims(claims,key);
    }catch{throw Error("chunk_receipt_signer_refused");}
  }
}

// Separate named service capability: bind only to the physical coordinator.
export class PhysicalDeltaReceiptSigner extends WorkerEntrypoint<Env>{
  sign(body:string){if(this.env.PHYSICAL_DELTA_ENABLED!=="true")throw Error("physical_delta_unavailable");return signPhysicalReceipt(body,this.env.CHUNK_RECEIPT_PRIVATE_JWK);}
  verify(body:string,signature:string){return this.env.PHYSICAL_DELTA_ENABLED==="true"?verifyPhysicalReceipt(body,signature,this.env.CHUNK_RECEIPT_PRIVATE_JWK):false;}
  verifyRoot(receipt:unknown){return this.env.PHYSICAL_DELTA_ENABLED==="true"?verifyHistoricalPhysicalRoot(receipt,this.env.CHUNK_RECEIPT_PRIVATE_JWK):false;}
}
