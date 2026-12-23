import {createServer} from "node:https";
import {createHash,sign} from "node:crypto";
import {pathToFileURL} from "node:url";
import {once} from "node:events";
const [line]=String(await new Promise(resolve=>{let input="";process.stdin.on("data",b=>{input+=b;if(input.includes("\n"))resolve(input);});})).split("\n");
const config=JSON.parse(line);
const {privateChunkHTTP}=await import(pathToFileURL(config.handler).href);
const digest=b=>createHash("sha256").update(b).digest("hex");
let manifest, manifestSHA, receipt, lost=false;
const phases=new Map(), stored=new Map();
const validate=(cred)=>{if(cred.nodeId!=="node"||cred.token!=="fixture"||cred.proof!=="A".repeat(86))throw Error("fixture proof");};
const coordinator={
 async receipt(raw,d,cred){validate(cred);if(digest(raw)!==d)throw Error("manifest");return receipt??null;},
 async begin(raw,d,cred){validate(cred);if(digest(raw)!==d)throw Error("manifest");manifest=JSON.parse(raw);manifestSHA=d;if(config.compact==="true")return {manifestSHA256:d,ensureProtocol:2,progress:manifest.chunkSHA256s.map((_,i)=>phases.get(i)??0).join("")};},
 async status(d,i,h,cred){validate(cred);if(d!==manifestSHA||manifest.chunkSHA256s[i]!==h)throw Error("scope");return {phase:phases.get(i)??0};},
 async operation(action,d,i,h,cred,body){await this.status(d,i,h,cred);let p=phases.get(i)??0;if(action==="stage"){if(p!==0||digest(body)!==h)throw Error("stage");stored.set(i,body);phases.set(i,1);}else if(action==="promote"&&p===1)phases.set(i,2);else if(action==="verify"&&p===2)phases.set(i,3);else throw Error("phase");},
 async ensure(d,i,h,cred,body){const {phase}=await this.status(d,i,h,cred);if(digest(body)!==h)throw Error("body hash");for(const action of ["stage","promote","verify"].slice(phase))await this.operation(action,d,i,h,cred,action==="stage"?body:undefined);},
 async ensureRange(d,i,h,count,cred,body){validate(cred);const hs=manifest.chunkSHA256s.slice(i,i+count);if(d!==manifestSHA||hs.length!==count||digest(hs.join(""))!==h)throw Error("range");for(let j=0;j<count;j++){const chunk=body.subarray(j*1024*1024,(j+1)*1024*1024);await this.ensure(d,i+j,hs[j],cred,chunk);}},
 async commit(d,cred){validate(cred);if(d!==manifestSHA||phases.size!==manifest.chunkSHA256s.length||[...phases.values()].some(p=>p!==3))throw Error("progress");const h=createHash("sha256");for(let i=0;i<phases.size;i++)h.update(stored.get(i));if(h.digest("hex")!==manifest.cipherSHA256)throw Error("digest");
 const now=Math.floor(Date.now()/1000),m=manifest;
 const claims=["wick-chunk-receipt-v1",d,m.workspace,m.dataset,m.sender,m.receiver,m.snapshotId,m.keyId,m.keyEpoch,m.generation,m.generation-1,m.plainBytes,m.cipherBytes,m.cipherSHA256,now,now+120];
 receipt={claims,signature:sign("sha256",Buffer.from("wick/snapshot-chunk-receipt/v1\0"+JSON.stringify(claims)),config.authorityKey).toString("base64")};return receipt;}
};
const recipient={
 validate(cred){if(!manifest||!receipt||cred.nodeId!==manifest.receiver||cred.token!=="fixture"||cred.proof!=="A".repeat(86))throw Error("fixture receiver proof");},
 async renewReceipt(raw,d,cred){this.validate(cred);if(d!==manifestSHA||digest(raw)!==d)throw Error("manifest");return receipt;},
 async readChunk(d,i,h,cred){this.validate(cred);if(d!==manifestSHA||phases.get(i)!==3||manifest.chunkSHA256s[i]!==h)throw Error("scope");return Uint8Array.from(stored.get(i));}
};
let endpoint,handler;
const server=createServer({key:config.tlsKey,cert:config.cert},async(req,res)=>{
 try{
  const parts=[];let count=0;for await(const part of req){ count+=part.length;if(count>(config.compact==="true"?4:1)*1024*1024)throw Error("fixture body");parts.push(part); }
  const body=count?Buffer.concat(parts):null;
  const r=await handler(new Request("https://127.0.0.1:"+server.address().port+req.url,{method:req.method,headers:req.headers,body}));
  if(req.url.endsWith("/commit")&&r.status===200&&!lost){lost=true;res.destroy();return;}
  res.writeHead(r.status,Object.fromEntries(r.headers));res.end(Buffer.from(await r.arrayBuffer()));
 }catch{res.writeHead(500);res.end();}
});
server.listen(0,"127.0.0.1");await once(server,"listening");endpoint="https://127.0.0.1:"+server.address().port+"/chunks";
handler=privateChunkHTTP(endpoint,coordinator,recipient);
console.log(endpoint);

