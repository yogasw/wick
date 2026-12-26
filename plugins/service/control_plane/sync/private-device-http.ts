// Shared bounded native machine HTTP primitives; no route or authentication authority.
const deny=()=>Error("private_device_request_invalid");
export const unbase64=(s:string,max:number)=>{
  if(s.length<1||s.length>max||!/^[A-Za-z0-9_-]+$/u.test(s))throw deny();
  const decoded=atob(s.replaceAll("-","+").replaceAll("_","/"));
  if(btoa(decoded).replaceAll("+","-").replaceAll("/","_").replace(/=+$/u,"")!==s)throw deny();
  return new TextDecoder("utf-8",{fatal:true}).decode(Uint8Array.from(decoded,c=>c.charCodeAt(0)));
};
export const json=(obj:unknown,status=200,headers:Record<string,string>={})=>new Response(JSON.stringify(obj),{status,headers:{"content-type":"application/json","cache-control":"no-store",...headers}});
export async function readBoundedBody(req:Request,max:number){
  const length=req.headers.get("content-length");
  if(!length||!/^[1-9][0-9]*$/u.test(length)||Number(length)>max||!req.body)throw deny();
  const bytes=new Uint8Array(Number(length)),r=req.body.getReader();let n=0;
  try{for(;;){const next=await r.read();if(next.done)break;if(n+next.value.length>bytes.length)throw deny();bytes.set(next.value,n);n+=next.value.length;}}
  catch(e){await r.cancel().catch(()=>{});throw e;}finally{r.releaseLock();}
  if(n!==bytes.length)throw deny();return bytes;
}
export async function requireEmptyBody(req:Request){
  if((req.headers.get("content-length")??"0")!=="0")throw deny();
  // Network-created Requests can expose an empty ReadableStream rather than
  // null even when Content-Length is zero. Confirm EOF instead of treating
  // that transport representation as data. Any yielded chunk is denied.
  if(req.body===null)return;
  const reader=req.body.getReader();
  try{
    const first=await reader.read();
    if(!first.done){await reader.cancel().catch(()=>{});throw deny();}
  }finally{reader.releaseLock();}
}
