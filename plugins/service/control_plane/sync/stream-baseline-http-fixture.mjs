// Synthetic loopback authority for the native Go transport test. No real
// credentials, database, R2 binding, or external network access.
import {createHash, sign} from "node:crypto";
import {createServer} from "node:https";
import {createInterface} from "node:readline";
import {Readable} from "node:stream";
import {privateBaselineHandler} from "./stream-baseline-http.mjs";

const lines=createInterface({input:process.stdin,terminal:false});
const config=JSON.parse((await lines[Symbol.asyncIterator]().next()).value);
lines.close();

function digest() {
  const hash=createHash("sha256");
  let resolve;
  const out=new WritableStream({write(x){hash.update(x)},close(){resolve(hash.digest())}});
  out.digest=new Promise(r=>{resolve=r});
  return out;
}

const staged=new Map(), immutables=new Map();
const record=(key,body,customMetadata)=>({key,size:body.length,customMetadata,
  body:new Blob([body]).stream(),
  checksums:{sha256:Uint8Array.from(createHash("sha256").update(body).digest()).buffer}});
const staging={
  async head(key){return staged.has(key)},
  async createMultipartUpload(key,{customMetadata}) {
    const chunks=[];
    return {uploadId:"loopback-parts",
      async uploadPart(partNumber,bytes){chunks.push(Buffer.from(bytes));return {partNumber,etag:String(partNumber)}},
      async complete(){
        const body=Buffer.concat(chunks);
        staged.set(key,{body,customMetadata});
        return {key,size:body.length};
      },
      async abort(){}
    };
  },
  async get(key) {
    const item=staged.get(key);
    if(!item) return null;
    return record(key,item.body,item.customMetadata);
  }
};
const immutable={
  async put(key,stream,opts) {
    if(opts.onlyIf.get("If-None-Match")!=="*"||immutables.has(key)) throw Error("unexpected duplicate provider write");
    const body=Buffer.from(await new Response(stream).arrayBuffer());
    if(createHash("sha256").update(body).digest("hex")!==opts.sha256) throw Error("provider checksum mismatch");
    immutables.set(key,{body,customMetadata:opts.customMetadata});
    return record(key,body,opts.customMetadata);
  },
  async get(key) {
    const item=immutables.get(key);
    if(!item) return null;
    return record(key,item.body,item.customMetadata);
  }
};

let handler, endpoint, committed=null, uploads=0;
const seenProofs=new Set();
const server=createServer({cert:config.cert,key:config.tlsKey},async(req,res)=>{
  try {
    const upload=req.method==="PUT";
    const request=new Request(new URL(req.url,endpoint),{method:req.method,headers:req.headers,
      ...(upload?{body:Readable.toWeb(req),duplex:"half"}:{})});
    if(upload&&++uploads!==1) {
      res.writeHead(409);
      res.end();
      return;
    }
    const out=await handler(request);
    if(upload&&out.status===200) {
      // Durable receipt exists; simulate response loss after commit.
      res.destroy();
      return;
    }
    res.writeHead(out.status,Object.fromEntries(out.headers));
    res.end(await out.text());
  } catch {
    res.writeHead(500);
    res.end();
  }
});

await new Promise(resolve=>server.listen(0,"127.0.0.1",resolve));
endpoint="https://127.0.0.1:"+server.address().port+"/private/baseline";
handler=privateBaselineHandler({endpoint,staging,immutable,digest,
  fixedLength:()=>new TransformStream(),
  async authenticate({method,url,metadata,proof,scope}) {
    const prefix=method+"|"+url+"|"+metadata+"|";
    if(!proof.startsWith(prefix)||seenProofs.has(proof)||scope.workspace!=="lab"||
      scope.sender!=="node"||scope.receiver!=="restore"||scope.dataset!=="notes"||
      scope.snapshotId!=="initial"||scope.keyId!=="dataset-key"||scope.generation!==1||scope.keyEpoch!==1) return null;
    seenProofs.add(proof);
    return {async requireCurrent(current){return current===scope}};
  },
  async findReceipt(){
    // Only the lookup following one committed upload can recover a receipt.
    if(committed&&(uploads!==1||staged.size!==1||immutables.size!==1||seenProofs.size!==3)) {
      throw Error("unexpected retry or receipt state");
    }
    return committed;
  },
  async commitReceipt(m,verified) {
    if(committed||uploads!==1||verified.created!==true) throw Error("unexpected publication");
    const now=Math.floor(Date.now()/1000);
    // Match the existing StreamGrant wire order and v3 signature domain.
    // The receiving Go transport checks the authority signature itself.
    const grant={format:m.format,storage_ref:verified.immutableRef,expected_generation:m.expectedGeneration,
      scope:{Workspace:m.workspace,Sender:m.sender,Receiver:m.receiver,SnapshotID:m.snapshotId,
        Dataset:m.dataset,KeyID:m.keyId,PlainBytes:m.plainBytes},
      generation:m.generation,key_epoch:m.keyEpoch,cipher_bytes:m.cipherBytes,cipher_sha256:m.cipherSHA256,
      issued_at_unix:now,expires_at_unix:now+60};
    const signature=sign("sha256",Buffer.from("wick/snapshot-stream-grant/v3\x00"+JSON.stringify(grant)),
      {key:config.authorityKey,dsaEncoding:"der"}).toString("base64");
    committed={grant,signature};
    return committed;
  }});
console.log(endpoint);
