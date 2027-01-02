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

// Caller-side positive liveness for private Durable Objects (chunk progress,
// key envelope registry). One staging/proof pass asks the same source's
// liveness dozens of times, and every ask was one identity RPC (then one
// Registry DO request). Same rule as above: only "live" is remembered for
// LIVE_CACHE_MS, a denial or error is never cached, concurrent callers share
// one in-flight check. Every other identity method passes through unchanged.
type LiveIdentity={isProofRegisteredAndNotRevoked(workspace:string,node:string):Promise<boolean>};
const liveInFlight=new Map<string,{until:number,value:Promise<boolean>}>();
export function memoizedLiveness<T extends LiveIdentity>(identity:T|undefined,now:()=>number=Date.now):T|undefined{
  if(!identity)return identity;
  const check=(workspace:string,node:string):Promise<boolean>=>{
    const key=JSON.stringify([workspace,node]),t=now(),hit=liveInFlight.get(key);
    if(hit&&hit.until>t)return hit.value;
    if(hit)liveInFlight.delete(key);
    if(liveInFlight.size>=256)liveInFlight.clear();
    const value=Promise.resolve().then(()=>identity.isProofRegisteredAndNotRevoked(workspace,node)).then(v=>{
      if(v!==true&&liveInFlight.get(key)?.value===value)liveInFlight.delete(key);
      return v===true;
    },err=>{if(liveInFlight.get(key)?.value===value)liveInFlight.delete(key);throw err;});
    liveInFlight.set(key,{until:t+LIVE_CACHE_MS,value});
    return value;
  };
  // A Workers RPC stub method is callable but not a real Function: reading
  // .bind/.call/.apply on it names another remote property instead of
  // Function.prototype, so authenticateIntent through v.bind(target) never
  // reached the identity service (every physical/key/step-up proof denied).
  // Forward as a plain method call on the binding at call time.
  return new Proxy(identity,{get(target,prop){
    if(prop==="isProofRegisteredAndNotRevoked")return check;
    const v=Reflect.get(target,prop);
    if(typeof v!=="function"||prop==="then")return v;
    const methods=target as unknown as Record<PropertyKey,(...args:unknown[])=>unknown>;
    return (...args:unknown[])=>methods[prop](...args);
  }});
}
export function clearMemoizedLiveness(){liveInFlight.clear();}
