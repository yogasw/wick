import {
  gateMachineEnabled, gateMachineOrigin, gateMachineRequest, gateSiteOrigin,
} from './index.ts'
import { GATE_MACHINE_PREFIX } from './device-proof.ts'
import type { WorkerEnv } from './types.ts'
import { privateChunkHTTP } from '../../sync/chunk-private-http.ts'
import { privateKeyEnvelopeHTTP } from '../../sync/key-envelope-private-http.ts'

export const CHUNK_MACHINE_PATH = '/v1/chunks'
export const KEY_ENVELOPE_MACHINE_PATH = '/v1/key-envelopes'
const chunkPost = new Set(['receipt','begin','status','promote','verify','commit','renew_receipt','read_chunk','verify_policy'])
function isChunkPath(path:string):boolean {
  return path === CHUNK_MACHINE_PATH || path.startsWith(CHUNK_MACHINE_PATH + '/')
}
function isKeyEnvelopePath(path:string):boolean {
  return path === KEY_ENVELOPE_MACHINE_PATH || path.startsWith(KEY_ENVELOPE_MACHINE_PATH + '/')
}

export interface OwnerIngress {
  fetch(request: Request, env: WorkerEnv, ctx: ExecutionContext): Response | Promise<Response>
}

function error(code: string, status: number, headers: Record<string, string> = {}): Response {
  return Response.json({ error: code }, { status, headers: { 'cache-control': 'no-store', ...headers } })
}

function edgeIP(request: Request): string | null {
  // Cloudflare supplies this for direct traffic. Do not consult forwarded or
  // client-selectable IP headers, and do not use IP in device authorization.
  const value = request.headers.get('cf-connecting-ip') ?? ''
  if (value.length > 45) return null
  if (/^(?:0|[1-9]\d{0,2})(?:\.(?:0|[1-9]\d{0,2})){3}$/.test(value)) {
    return value.split('.').every(part => Number(part) <= 255) ? value : null
  }
  if (!value.includes(':') || !/^[0-9a-f:.]+$/i.test(value)) return null
  try {
    const ip = new URL('https://[' + value + ']/').hostname.slice(1, -1)
    // This provider-assigned value represents cross-zone Worker subrequests.
    return ip === '2a06:98c0:3600::103' ? null : ip
  } catch {
    return null
  }
}

// Native device HTTPS only. The private coordinator authenticates independently
// against the enrolled proof-v1 identity service. This edge handler never
// receives a bucket, signing key, grant issuer or raw storage capability.
export async function chunkMachineFetch(request: Request, env: WorkerEnv): Promise<Response> {
  const url = new URL(request.url)
  const origin = gateMachineOrigin(env)
  const action = url.pathname.startsWith(CHUNK_MACHINE_PATH + '/') ? url.pathname.slice(CHUNK_MACHINE_PATH.length + 1) : ''
  if (!origin || request.url !== origin + CHUNK_MACHINE_PATH + '/' + action ||
      !((action === 'stage' && request.method === 'PUT') || (chunkPost.has(action) && request.method === 'POST')) ||
      env.GATE_MACHINE_INGRESS_ENABLED !== 'true' || env.GATE_CHUNK_INGRESS_ENABLED !== 'true') {
    return error('not_found', 404)
  }
  if (!gateMachineEnabled(env) || env.ENROLLED_SYNC_CHUNK_IDENTITY !== 'true' ||
      typeof env.GATE_MACHINE_RATE_LIMITER?.limit !== 'function' ||
      !env.CHUNK_COORDINATOR || !env.CHUNK_RECIPIENT_COORDINATOR ||
      !['receipt','begin','status','operation','commit'].every(k => typeof (env.CHUNK_COORDINATOR as any)[k] === 'function') ||
      !['renewReceipt','readChunk'].every(k => typeof (env.CHUNK_RECIPIENT_COORDINATOR as any)[k] === 'function')) {
    return error('machine_unavailable', 503)
  }
  const denied=await backupMachineAdmission(request,env)
  if(denied)return denied
  try {
    return await privateChunkHTTP(origin + CHUNK_MACHINE_PATH,env.CHUNK_COORDINATOR,env.CHUNK_RECIPIENT_COORDINATOR)(request)
  } catch {
    return error('machine_unavailable', 503)
  }
}

// The envelope endpoint and chunk endpoint share the already configured
// machine limiter budget. No new namespace or throughput bypass.
async function backupMachineAdmission(request:Request,env:WorkerEnv):Promise<Response|null>{
  const ip=edgeIP(request)
  if(!ip||request.headers.has('origin'))return error('machine_request_denied',403)
  if(typeof env.GATE_MACHINE_RATE_LIMITER?.limit!=='function')return error('machine_unavailable',503)
  try{
    const limited=await env.GATE_MACHINE_RATE_LIMITER.limit({key:env.WORKSPACE_ID+':chunks:'+ip})
    if(limited?.success===false)return error('rate_limited',429,{'retry-after':'60'})
    if(limited?.success!==true)return error('machine_unavailable',503)
    return null
  }catch{return error('machine_unavailable',503)}
}

// Native machine origin only, independent default-off flag. The two
// capabilities handle only opaque bounded ciphertext, not policy or raw keys.
export async function keyEnvelopeMachineFetch(request:Request,env:WorkerEnv):Promise<Response>{
  const url=new URL(request.url),origin=gateMachineOrigin(env)
  const action=url.pathname.startsWith(KEY_ENVELOPE_MACHINE_PATH+'/')?url.pathname.slice(KEY_ENVELOPE_MACHINE_PATH.length+1):''
  if(!origin||request.url!==origin+KEY_ENVELOPE_MACHINE_PATH+'/'+action||
    !((action==='store_key_envelope'&&request.method==='PUT')||(action==='read_key_envelope'&&request.method==='POST'))||
    env.GATE_MACHINE_INGRESS_ENABLED!=='true'||env.GATE_KEY_ENVELOPE_INGRESS_ENABLED!=='true')return error('not_found',404)
  if(!gateMachineEnabled(env)||env.ENROLLED_SYNC_CHUNK_IDENTITY!=='true'||
    typeof env.KEY_ENVELOPE_PUBLISHER?.publish!=='function'||typeof env.KEY_ENVELOPE_RECIPIENT?.read!=='function'||
    typeof env.GATE_MACHINE_RATE_LIMITER?.limit!=='function')return error('machine_unavailable',503)
  const denied=await backupMachineAdmission(request,env)
  if(denied)return denied
  try{return await privateKeyEnvelopeHTTP(origin+KEY_ENVELOPE_MACHINE_PATH,env.KEY_ENVELOPE_PUBLISHER,env.KEY_ENVELOPE_RECIPIENT)(request)}
  catch{return error('machine_unavailable',503)}
}

export async function machineFetch(request: Request, env: WorkerEnv): Promise<Response> {
  if (isChunkPath(new URL(request.url).pathname)) return chunkMachineFetch(request,env)
  if (isKeyEnvelopePath(new URL(request.url).pathname)) return keyEnvelopeMachineFetch(request,env)
  const route = gateMachineRequest(request, env)
  if (!route || env.GATE_MACHINE_INGRESS_ENABLED !== 'true') return error('not_found', 404)
  if (!gateMachineEnabled(env) || typeof env.GATE_MACHINE_RATE_LIMITER?.limit !== 'function' ||
      typeof env.REGISTRY?.idFromName !== 'function' || typeof env.REGISTRY?.get !== 'function') {
    return error('machine_unavailable', 503)
  }

  const ip = edgeIP(request)
  if (!ip) return error('machine_request_denied', 403)
  try {
    const limited = await env.GATE_MACHINE_RATE_LIMITER!.limit({
      key: env.WORKSPACE_ID + ':' + route.operation + ':' + ip,
    })
    if (limited?.success === false) return error('rate_limited', 429, { 'retry-after': '60' })
    if (limited?.success !== true) return error('machine_unavailable', 503)

    const url = new URL(request.url)
    url.pathname = GATE_MACHINE_PREFIX + url.pathname
    const forwarded = new Request(url, request)
    forwarded.headers.set('x-wick-gate-machine-workspace', env.WORKSPACE_ID as string)
    const registry = env.REGISTRY!.get(env.REGISTRY!.idFromName(env.WORKSPACE_ID as string))
    return await registry.fetch(forwarded)
  } catch {
    return error('machine_unavailable', 503)
  }
}

// Compose with the existing owner Access wrapper. Do not pass the raw registry
// Worker as ownerIngress; keep its existing Access and owner allowlist intact.
export function withMachineIngress(ownerIngress: OwnerIngress) {
  return {
    fetch(request: Request, env: WorkerEnv, ctx: ExecutionContext): Response | Promise<Response> {
      const origin = new URL(request.url).origin
      if (origin === gateMachineOrigin(env)) return machineFetch(request, env)
      if (isChunkPath(new URL(request.url).pathname)||isKeyEnvelopePath(new URL(request.url).pathname)) return error('not_found', 404)
      if (origin === gateSiteOrigin(env.DASHBOARD_ORIGIN)) return ownerIngress.fetch(request, env, ctx)
      return error('not_found', 404)
    },
  }
}


