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
