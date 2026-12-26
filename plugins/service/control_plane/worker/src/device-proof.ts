import { bytes, encode, isToken } from './auth.ts'
import type { NodeRecord, WorkerEnv } from './types.ts'

export type AuthMode = 'proof-v1' | 'legacy'

const enc = new TextEncoder()
// Private path the gate machine ingress forwards to. It lives here, not in
// index.ts: a Worker's main module may only export handlers, and workerd
// refuses to start one that exports a string.
export const GATE_MACHINE_PREFIX = '/__wick-private/gate-machine'
export const SYNC_PROOF_PATH = '/__wick-private/enrolled-sync/proof'
export const MAX_SYNC_INTENT_BYTES = 1536

function authMode(config: string | undefined, previousProofAlias = false): AuthMode | null {
  if (config === undefined || config === 'proof-v1' || (previousProofAlias && config === 'true')) return 'proof-v1'
  if (config === 'legacy') return 'legacy'
  return null
}

export function proofModeValid(env: WorkerEnv): boolean {
  return authMode(env.NODE_REQUEST_AUTH) !== null
}

export function enrolledSyncAuthMode(env: WorkerEnv): AuthMode | null {
  // Retain the previous secure spelling as a migration alias. Only exact
  // "legacy" opts out; empty/invalid settings never select a weaker mode.
  return authMode(env.ENROLLED_SYNC_DEVICE_PROOF, true)
}

// The production chunk capability requires proof-v1 and is independent of
// the development staging/legacy compatibility switch. Fail closed on typos.
export function chunkIdentityEnabled(env: WorkerEnv): boolean {
  return env.ENROLLED_SYNC_CHUNK_IDENTITY === "true" &&
    env.ENROLLED_SYNC_STAGING !== "true" &&
    proofModeValid(env) && env.NODE_REQUEST_AUTH !== "legacy" &&
    enrolledSyncAuthMode(env) === "proof-v1"
}

export function needsDeviceProof(env: WorkerEnv, node?: Pick<NodeRecord, 'requiresDeviceProof' | 'legacyDeviceAuthExplicit'> | null): boolean {
  return authMode(env.NODE_REQUEST_AUTH) !== 'legacy' || (node != null &&
    (node.requiresDeviceProof === true || node.legacyDeviceAuthExplicit !== true))
}

export async function deviceProofInput(workspace: unknown, nodeId: string, method: string, path: string,
  sequence: string, tokenHash: string, body: BufferSource): Promise<Uint8Array> {
  const bodyHash = encode(new Uint8Array(await crypto.subtle.digest('SHA-256', body)))
  return enc.encode(JSON.stringify([
    'wick-control-plane:node-request:v1', workspace, nodeId, method, path, sequence, tokenHash, bodyHash,
  ]))
}

export async function verifyDeviceProof(node: Pick<NodeRecord, 'id' | 'deviceKey'> | null | undefined, workspace: unknown,
  request: Request, tokenHash: string, body: BufferSource): Promise<boolean> {
  try {
    const encoded = request.headers.get('x-wick-device-proof') ?? ''
    const seq = request.headers.get('x-wick-sequence') ?? ''
    const url = new URL(request.url)
    if (request.method !== 'POST' || url.search || request.url.endsWith('?') || url.hash ||
        !/^[1-9]\d{0,15}$/.test(seq) || !Number.isSafeInteger(Number(seq)) ||
        encoded.length !== 86 || !node?.deviceKey || !isToken(tokenHash)) return false
    const raw = bytes(encoded)
    if (raw.length !== 64 || encode(raw) !== encoded) return false
    const key = await crypto.subtle.importKey(
      'jwk', node.deviceKey as JsonWebKey, { name: 'ECDSA', namedCurve: 'P-256' }, false, ['verify'],
    )
    return await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' }, key, raw,
      await deviceProofInput(workspace, node.id, request.method, url.pathname, seq, tokenHash, body),
    )
  } catch {
    return false
  }
}
