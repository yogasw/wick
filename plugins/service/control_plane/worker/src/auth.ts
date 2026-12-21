// Cloudflare Access user tokens only; this is independent of node auth.
import type { CommandProposal, WorkerEnv } from './types.ts'

export interface AccessJWK extends JsonWebKey { kid?: string }
export type FetchKeys = (team: string, refresh: boolean) => Promise<AccessJWK[]>
export interface VerifyOwnerOptions { fetchKeys?: FetchKeys, now?: () => number, maxTokenAgeSeconds?: number }
export type SignedCommandFields = Omit<CommandProposal, 'signature'>
const enc = new TextEncoder()
const dec = new TextDecoder()
const b64 = /^[A-Za-z0-9_-]+$/
const teamPattern = /^https:\/\/[a-z0-9-]+\.cloudflareaccess\.com$/

export function bytes(value: string): Uint8Array<ArrayBuffer> {
  if (!b64.test(value)) throw new Error('invalid base64url')
  return Uint8Array.from(atob(value.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0))
}

export function encode(data: Uint8Array): string {
  return btoa(String.fromCharCode(...data)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function token(): string {
  return encode(crypto.getRandomValues(new Uint8Array(32)))
}
export const isToken = (text: unknown): text is string => typeof text === 'string' && /^[A-Za-z0-9_-]{43}$/.test(text)
export async function digest(value: string): Promise<string> {
  return encode(new Uint8Array(await crypto.subtle.digest('SHA-256', enc.encode(value))))
}

export const OWNER_REAUTH = 'owner_reauth'

const jwksCache = new Map<string, { keys: AccessJWK[], until: number }>()
// A forced refresh (unknown kid) runs at most once per floor per team, so a
// stream of tokens with random kids cannot turn every request into an
// outbound certs fetch. A real key rotation is picked up within the floor.
const JWKS_REFRESH_FLOOR_MS = 10_000
const jwksRefreshedAt = new Map<string, number>()

export async function fetchAccessKeys(team: string, refresh: boolean): Promise<AccessJWK[]> {
  const cached = jwksCache.get(team)
  const fresh = cached && cached.until > Date.now()
  if (!refresh && fresh) return cached!.keys
  // The floor only holds back a forced refresh while the cache is still
  // valid. An expired key set is never served: it is fetched again (or the
  // fetch fails closed), whatever the floor says.
  if (refresh && fresh && Date.now() - (jwksRefreshedAt.get(team) ?? 0) < JWKS_REFRESH_FLOOR_MS) return cached!.keys
  jwksRefreshedAt.set(team, Date.now())
  const response = await fetch(team + '/cdn-cgi/access/certs', {
    redirect: 'manual',
    headers: { accept: 'application/json' },
    signal: AbortSignal.timeout(5000),
  })
  if (!response.ok) throw new Error('unavailable JWKS')
  const doc = await response.json<{ keys?: unknown }>()
  if (!Array.isArray(doc.keys)) throw new Error('missing JWKS')
  jwksCache.set(team, { keys: doc.keys as AccessJWK[], until: Date.now() + 300_000 })
  return doc.keys as AccessJWK[]
}

export async function verifyOwner(request: Request, env: WorkerEnv,
  { fetchKeys = fetchAccessKeys, now = Date.now, maxTokenAgeSeconds }: VerifyOwnerOptions = {}): Promise<string | null> {
  // Copying a JWT claim is not sufficient: all claims below are from a
  // token whose signature has been checked against the fixed Access issuer.
  try {
    const team = env.ACCESS_TEAM_URL
    const subject = env.ACCESS_OWNER_SUB
    const audience = env.ACCESS_AUDIENCE
    if (!teamPattern.test(team as string) || !subject || !audience) return null
    const jwt = request.headers.get('cf-access-jwt-assertion') ?? ''
    if (jwt.length > 16384) return null
    const parts = jwt.split('.')
    if (parts.length !== 3) return null
    const [head, body, signature] = parts
    const header = JSON.parse(dec.decode(bytes(head)))
    if (header.alg !== 'RS256' || typeof header.kid !== 'string' || !header.kid) return null
    const payload = JSON.parse(dec.decode(bytes(body)))
    const current = Math.floor(now() / 1000)
    if (payload.iss !== team || payload.sub !== subject || !payload.email ||
        payload.type !== 'app' ||
        !Array.isArray(payload.aud) || !payload.aud.includes(audience) ||
        !Number.isSafeInteger(payload.exp) || payload.exp <= current ||
        (payload.nbf != null && (!Number.isSafeInteger(payload.nbf) || payload.nbf > current))) return null
    if (maxTokenAgeSeconds !== undefined && (!Number.isSafeInteger(maxTokenAgeSeconds) || maxTokenAgeSeconds <= 0 ||
        !Number.isSafeInteger(payload.iat) || payload.iat > current || current - payload.iat >= maxTokenAgeSeconds)) return null
    const match = (key: AccessJWK) => key.kid === header.kid && key.kty === 'RSA' &&
      (!key.alg || key.alg === 'RS256') && (!key.use || key.use === 'sig')
    let jwk = (await fetchKeys(team as string, false)).find(match)
    if (!jwk) jwk = (await fetchKeys(team as string, true)).find(match)
    if (!jwk) return null
    const cryptoKey = await crypto.subtle.importKey(
      'jwk', jwk, { name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256' }, false, ['verify'],
    )
    return await crypto.subtle.verify(
      'RSASSA-PKCS1-v1_5', cryptoKey, bytes(signature), enc.encode(head + '.' + body),
    ) ? subject : null
  } catch {
    return null
  }
}

export function sameOriginMutation(request: Request, env: WorkerEnv): boolean {
  // Browsers automatically attach Access cookies, so never accept a
  // cross-origin mutation. Explicitly configured HTTPS dashboard origin.
  try {
    const configured = new URL(env.DASHBOARD_ORIGIN as string)
    return configured.protocol === 'https:' && configured.origin === env.DASHBOARD_ORIGIN &&
      request.headers.get('origin') === configured.origin
  } catch {
    return false
  }
}

export function signingInput(command: SignedCommandFields): Uint8Array {
  return new TextEncoder().encode(JSON.stringify([
    'wick-control-plane:command:v2', command.workspace, command.nodeId,
    command.id, command.kind, command.connectorId, command.revision ?? null,
    command.issuedAt, command.expiresAt, command.order,
  ]))
}

export async function signCommand(command: SignedCommandFields, env: WorkerEnv): Promise<string> {
  const key = await crypto.subtle.importKey(
    'jwk', JSON.parse(env.COMMAND_SIGNING_JWK as string) as JsonWebKey, { name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign'],
  )
  const signature = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, key, signingInput(command))
  return encode(new Uint8Array(signature))
}

// Thrown when the private signer refuses the owner proof itself (for example
// an Access token older than the signer's freshness window). Any other signer
// failure (disabled, misconfigured, clock skew, key fetch) stays a 503.
export class SignerRefused extends Error {
  constructor() {
    super('command signer refused the owner proof')
    this.name = 'SignerRefused'
  }
}

export async function signRegistryCommand(proposal: CommandProposal, env: WorkerEnv, request: Request): Promise<string> {
  const mode = env.COMMAND_SIGNING_MODE === undefined ? 'private' : env.COMMAND_SIGNING_MODE
  // A local JWK is never an implicit fallback. Legacy is an isolated
  // preview-only compatibility choice, and may not coexist with a binding.
  if (mode === 'legacy' && env.COMMAND_SIGNER === undefined &&
      typeof env.COMMAND_SIGNING_JWK === 'string' && env.COMMAND_SIGNING_JWK.length > 0) {
    return signCommand(proposal, env)
  }
  if (mode !== 'private' || !env.COMMAND_SIGNER || typeof env.COMMAND_SIGNER.sign !== 'function' ||
      env.COMMAND_SIGNING_JWK !== undefined) {
    throw new Error('command signer not configured')
  }
  const jwt = request.headers.get('cf-access-jwt-assertion')
  const origin = request.headers.get('origin')
  if (!jwt || jwt.length > 16_384 || !origin || origin.length > 256) throw new Error('owner proof required')
  const signature = await env.COMMAND_SIGNER.sign(proposal, { jwt, origin })
  // The private signer answers {refused: 'owner_reauth'} only when the
  // Access proof itself is rejected (stale, wrong owner, bad signature): the
  // owner must sign in again. null or anything else is a signer failure.
  if ((signature as { refused?: unknown } | null)?.refused === OWNER_REAUTH) throw new SignerRefused()
  if (typeof signature !== 'string' || signature.length !== 86 ||
      bytes(signature).length !== 64 || encode(bytes(signature)) !== signature) {
    throw new Error('command signer refused')
  }
  return signature
}

export function enrollmentInput(workspace: unknown, ticket: unknown, fingerprint: unknown, platform: unknown): Uint8Array {
  return enc.encode(JSON.stringify(['wick-control-plane:enroll:v1', workspace, ticket, fingerprint, platform]))
}

export async function verifyEnrollment(body: Record<string, unknown>, workspace: unknown): Promise<boolean> {
  try {
    const { ticket, fingerprint, platform, proof } = body
    const publicKey = body.publicKey as Record<string, unknown> | null | undefined
    if (!publicKey || publicKey.kty !== 'EC' || publicKey.crv !== 'P-256' ||
        !isToken(publicKey.x) || !isToken(publicKey.y) || Object.hasOwn(publicKey, 'd') ||
        typeof proof !== 'string' || proof.length !== 86) return false
    const { x, y } = publicKey
    const jwk: JsonWebKey = { kty: 'EC', crv: 'P-256', x: x as string, y: y as string }
    // Exactly the ordered JSON object used by the RFC 7638 EC JWK thumbprint.
    if (await digest(JSON.stringify({ crv: 'P-256', kty: 'EC', x, y })) !== fingerprint) return false
    const key = await crypto.subtle.importKey('jwk', jwk, { name: 'ECDSA', namedCurve: 'P-256' }, false, ['verify'])
    return await crypto.subtle.verify({ name: 'ECDSA', hash: 'SHA-256' }, key, bytes(proof),
      enrollmentInput(workspace, ticket, fingerprint, platform))
  } catch {
    return false
  }
}
