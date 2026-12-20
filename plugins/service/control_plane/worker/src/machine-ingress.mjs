import {
  GATE_MACHINE_PREFIX, gateMachineEnabled, gateMachineOrigin, gateMachineRequest, gateSiteOrigin,
} from './index.mjs'

function error(code, status, headers = {}) {
  return Response.json({ error: code }, { status, headers: { 'cache-control': 'no-store', ...headers } })
}

function edgeIP(request) {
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

export async function machineFetch(request, env) {
  const route = gateMachineRequest(request, env)
  if (!route || env.GATE_MACHINE_INGRESS_ENABLED !== 'true') return error('not_found', 404)
  if (!gateMachineEnabled(env) || typeof env.GATE_MACHINE_RATE_LIMITER?.limit !== 'function' ||
      typeof env.REGISTRY?.idFromName !== 'function' || typeof env.REGISTRY?.get !== 'function') {
    return error('machine_unavailable', 503)
  }

  const ip = edgeIP(request)
  if (!ip) return error('machine_request_denied', 403)
  try {
    const limited = await env.GATE_MACHINE_RATE_LIMITER.limit({
      key: env.WORKSPACE_ID + ':' + route.operation + ':' + ip,
    })
    if (limited?.success === false) return error('rate_limited', 429, { 'retry-after': '60' })
    if (limited?.success !== true) return error('machine_unavailable', 503)

    const url = new URL(request.url)
    url.pathname = GATE_MACHINE_PREFIX + url.pathname
    const forwarded = new Request(url, request)
    forwarded.headers.set('x-wick-gate-machine-workspace', env.WORKSPACE_ID)
    const registry = env.REGISTRY.get(env.REGISTRY.idFromName(env.WORKSPACE_ID))
    return await registry.fetch(forwarded)
  } catch {
    return error('machine_unavailable', 503)
  }
}

// Compose with the existing owner Access wrapper. Do not pass the raw registry
// Worker as ownerIngress; keep its existing Access and owner allowlist intact.
export function withMachineIngress(ownerIngress) {
  return {
    fetch(request, env, ctx) {
      const origin = new URL(request.url).origin
      if (origin === gateMachineOrigin(env)) return machineFetch(request, env)
      if (origin === gateSiteOrigin(env.DASHBOARD_ORIGIN)) return ownerIngress.fetch(request, env, ctx)
      return error('not_found', 404)
    },
  }
}
