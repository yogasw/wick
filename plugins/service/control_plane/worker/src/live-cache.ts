// Positive liveness is cached per isolate for a short TTL: the signer checks
// the same source's liveness several times per request and on every poll,
// and each check was one Registry Durable Object request. Only "live" is
// cached (never a denial), so a revocation takes effect within the TTL.
export const LIVE_CACHE_MS=20_000;
const liveCache=new Map<string,number>();
export function cachedLive(key:string,now=Date.now()):boolean{
  const until=liveCache.get(key);
  if(until===undefined)return false;
  if(until<=now){liveCache.delete(key);
      return false;}
  return true;
}
export function rememberLive(key:string,now=Date.now()){
  if(liveCache.size>=256)liveCache.clear();
  liveCache.set(key,now+LIVE_CACHE_MS);
}

// A positive validator identity (Registry DO read) is shared per isolate for
// the same short TTL, and concurrent callers share one in-flight read. Staging
// and proof passes ask for the same identity many times per second; a denial
// (null/throw) is never cached.
const identityCache=new Map<string,{until:number,value:Promise<unknown>}>();
export function cachedIdentity(key:string,load:()=>Promise<unknown>,now=Date.now()):Promise<unknown>{
  const hit=identityCache.get(key);
  if(hit&&hit.until>now)return hit.value;
  if(hit)identityCache.delete(key);
  if(identityCache.size>=64)identityCache.clear();
  const value=load().then(v=>{
    if(v===null||v===undefined||typeof v!=="object"||(v as {live?:unknown}).live!==true)identityCache.delete(key);
    return v;
  },err=>{identityCache.delete(key);throw err;});
  identityCache.set(key,{until:now+LIVE_CACHE_MS,value});
  return value;
}
