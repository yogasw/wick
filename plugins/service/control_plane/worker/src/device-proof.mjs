import { bytes, encode, isToken } from './auth.mjs'

const enc = new TextEncoder()
export const SYNC_PROOF_PATH = '/__wick-private/enrolled-sync/proof'
export const MAX_SYNC_INTENT_BYTES = 1536

function authMode(config, previousProofAlias = false) {
  if (config === undefined || config === 'proof-v1' || (previousProofAlias && config === 'true')) return 'proof-v1'
  if (config === 'legacy') return 'legacy'
  return null
}

export function proofModeValid(env) {
  return authMode(env.NODE_REQUEST_AUTH) !== null
}

export function enrolledSyncAuthMode(env) {
  // Retain the previous secure spelling as a migration alias. Only exact
  // "legacy" opts out; empty/invalid settings never select a weaker mode.
  return authMode(env.ENROLLED_SYNC_DEVICE_PROOF, true)
}

export function needsDeviceProof(env, node) {
  return authMode(env.NODE_REQUEST_AUTH) !== 'legacy' || (node != null &&
    (node.requiresDeviceProof === true || node.legacyDeviceAuthExplicit !== true))
}

export async function deviceProofInput(workspace, nodeId, method, path, sequence, tokenHash, body) {
  const bodyHash = encode(new Uint8Array(await crypto.subtle.digest('SHA-256', body)))
  return enc.encode(JSON.stringify([
    'wick-control-plane:node-request:v1', workspace, nodeId, method, path, sequence, tokenHash, bodyHash,
  ]))
}

export async function verifyDeviceProof(node, workspace, request, tokenHash, body) {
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
      'jwk', node.deviceKey, { name: 'ECDSA', namedCurve: 'P-256' }, false, ['verify'],
    )
    return await crypto.subtle.verify(
      { name: 'ECDSA', hash: 'SHA-256' }, key, raw,
      await deviceProofInput(workspace, node.id, request.method, url.pathname, seq, tokenHash, body),
    )
  } catch {
    return false
  }
}
