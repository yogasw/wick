// Owner-facing deployment wrapper. Static assets and registry routes are
// deliberately allowlisted; all other traffic fails before reaching Registry.
import worker from './index.ts';
import {verifyOwner} from './auth.ts';
import {ownerPolicyRoute,ownerPolicyStepUpHTTP} from './owner-policy-stepup-http.ts';
import type {WorkerEnv} from './types.ts';
type AssetMap=Readonly<Record<string,readonly [string,string]>>;
export function makeOwnerIngress(assets:AssetMap, revision:string, authorize=verifyOwner, downstream:{fetch(request:Request,env:WorkerEnv):Promise<Response>|Response}=worker) {
  const secure = {'cache-control':'private, no-store','x-content-type-options':'nosniff','referrer-policy':'no-referrer','x-wick-dashboard-revision':revision,'x-frame-options':'DENY'};
  return {async fetch(request:Request, env:WorkerEnv) {
    const u = new URL(request.url);
    if (u.origin !== env.DASHBOARD_ORIGIN) return new Response('Not found',{status:404,headers:secure});
    const asset = Object.hasOwn(assets,u.pathname) && ['GET','HEAD'].includes(request.method);
    const registryRead = request.method==='GET' && (['/v1/nodes','/v1/audit','/v1/storage/status','/v1/storage/progress','/v1/backup-v2/status'].includes(u.pathname) || /^\/v1\/pairings\/[A-Za-z0-9_-]{1,64}$/.test(u.pathname) || /^\/v1\/nodes\/[A-Za-z0-9_-]+\/revocation$/.test(u.pathname));
    const registryWrite = request.method==='POST' && (u.pathname==='/v1/pairings' || u.pathname==='/v1/pairings/challenge' || u.pathname==='/v1/join-r2/challenge' || u.pathname==='/v1/join-r2/approve' || u.pathname==='/v1/join-match/recheck' || /^\/v1\/nodes\/[A-Za-z0-9_-]+\/revoke$/.test(u.pathname));
    const syncNow=request.method==='POST' && /^\/v1\/nodes\/[A-Za-z0-9_-]{1,64}\/sync-now$/.test(u.pathname) && request.url===env.DASHBOARD_ORIGIN+u.pathname;
    const backupV2Request=request.method==='POST' && /^\/v1\/nodes\/[A-Za-z0-9_-]{1,64}\/backup-v2\/request\/(run|status)$/.test(u.pathname) && request.url===env.DASHBOARD_ORIGIN+u.pathname;
    const deviceAction=request.method==='POST' && /^\/v1\/nodes\/[A-Za-z0-9_-]{1,64}\/(install-token|repair|revocation\/retry)$/.test(u.pathname) && request.url===env.DASHBOARD_ORIGIN+u.pathname;
    // Fix / Update script: the one-time token in the path is the credential
    // (curl on the device has no owner session). Registry validates and consumes it.
    const install=/^\/install\/[A-Za-z0-9_-]{43}$/.test(u.pathname)&&request.method==='GET' || /^\/install\/[A-Za-z0-9_-]{43}\/report$/.test(u.pathname)&&request.method==='POST';
    if (install && u.search==='') return downstream.fetch(request,env);
    const policyRoute=ownerPolicyRoute(request,env.DASHBOARD_ORIGIN);
    if (!(asset || registryRead || registryWrite || syncNow || backupV2Request || deviceAction || policyRoute)) return new Response('Not found',{status:404,headers:secure});
    if (!await authorize(request,env)) return new Response('Forbidden',{status:403,headers:secure});
    if (policyRoute) return (await ownerPolicyStepUpHTTP(request,env)) ?? new Response('Not found',{status:404,headers:secure});
    if (!asset) return downstream.fetch(request,env);
    const [contentType,body]=assets[u.pathname];
    return new Response(request.method==='HEAD'?null:Uint8Array.from(atob(body),x=>x.charCodeAt(0)),{headers:{...secure,'content-type':contentType,'content-security-policy':"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"}});
  }};
}
