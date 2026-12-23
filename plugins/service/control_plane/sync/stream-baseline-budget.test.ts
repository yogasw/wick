import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {stageMultipart,STREAM_FORMAT,PROVIDER_STAGE_HARD_LIMIT} from "./stream-multipart.ts";
import {promoteV2} from "./stream-promotion.ts";

function digest() {
  const h = createHash("sha256");
  let complete;
  const s = new WritableStream({write(chunk){h.update(chunk)},close(){complete(h.digest())}});
  s.digest = new Promise(resolve => {complete = resolve});
  return s;
}

for (const [sizeMiB, budgetMiB] of [[176, 180], [185, 192]]) {
  test(`${sizeMiB} MiB ciphertext passes stage + verified promotion only with matching trusted budget`, async () => {
    const MiB=1024*1024, length=sizeMiB*MiB, ceiling=budgetMiB*MiB;
    const chunk=new Uint8Array(MiB).fill(62);
    const h=createHash("sha256");
    for(let i=0;i<length/chunk.length;i++) h.update(chunk);
    const cipherSHA256=h.digest("hex");
    const stream=()=>{
      let left=length;
      return new ReadableStream({pull(c){
        if(left===0) c.close();
        else {left-=chunk.length; c.enqueue(chunk);}
      }});
    };
    const raw={format:STREAM_FORMAT,workspace:"lab",dataset:"all",sender:"s",receiver:"r",
      snapshotId:"initial",keyId:"k",keyEpoch:1,generation:1,plainBytes:(sizeMiB-1)*MiB,cipherBytes:length,cipherSHA256};
    let uploaded=0, staged=null, immutable=null, puts=0;
    const record=(key,customMetadata)=>({key,customMetadata,size:length,
      checksums:{sha256:Uint8Array.from(Buffer.from(cipherSHA256,"hex")).buffer},body:stream()});
    const stagedHash=createHash("sha256");
    const staging={
      async head(){return null},
      async createMultipartUpload(key, {customMetadata}) {
        return {uploadId:"fixture-1",
          async uploadPart(partNumber, bytes){
            assert.ok(bytes.length<=8*MiB);
            uploaded+=bytes.length;
            stagedHash.update(bytes);
            return {partNumber,etag:String(partNumber)};
          },
          async complete(parts){
            assert.equal(parts.length,Math.ceil(sizeMiB/8));
            assert.equal(uploaded,length);
            assert.equal(stagedHash.digest("hex"),cipherSHA256);
            staged={key,customMetadata};
            return {key,size:length};
          },
          async abort(){assert.fail("unexpected upload abort")}
        };
      },
      async get(ref){assert.equal(ref,staged.key);return record(ref,staged.customMetadata)}
    };
    const stageDeps={bucket:staging,authorize:async()=>raw,digest};
    await assert.rejects(stageMultipart(stageDeps, {...raw,maxCipherBytes:ceiling}, stream()), /not_authorized/);
    await assert.rejects(stageMultipart({...stageDeps,maxCipherBytes:PROVIDER_STAGE_HARD_LIMIT+1}, raw, stream()), /invalid_cipher_limit/);
    await assert.rejects(stageMultipart({...stageDeps,maxCipherBytes:length-1}, raw, stream()), /not_authorized/);
    assert.equal(uploaded,0);
    const receipt=await stageMultipart({...stageDeps,maxCipherBytes:ceiling},raw,stream());
    const dest={
      async put(key,body,opts){
        puts++;
        assert.equal(opts.onlyIf.get("If-None-Match"),"*");
        const d=digest();
        await body.pipeTo(d);
        assert.equal(Buffer.from(await d.digest).toString("hex"),cipherSHA256);
        immutable={key,customMetadata:opts.customMetadata};
        return {key,size:length,customMetadata:opts.customMetadata};
      },
      async get(key){assert.equal(key,immutable.key);return record(key,immutable.customMetadata)}
    };
    const request={...receipt.scope,stageRef:receipt.key,expectedGeneration:0};
    const ref="wick-snapshot-stream-immutable/v2/lab/all/s/r/1/1/"+cipherSHA256;
    const promoteDeps={staging,dest,authorize:async()=>({...request,immutableRef:ref}),
      fixedLength:n=>{assert.equal(n,length);return new TransformStream()},newDigest:digest};
    await assert.rejects(promoteV2(promoteDeps, {...request,maxCipherBytes:ceiling}), /not_authorized/);
    await assert.rejects(promoteV2({...promoteDeps,maxCipherBytes:length-1},request), /not_authorized/);
    assert.equal(puts,0);
    const promoted=await promoteV2({...promoteDeps,maxCipherBytes:ceiling},request);
    assert.equal(promoted.immutableRef,ref);
    assert.equal(puts,1);
  });
}
