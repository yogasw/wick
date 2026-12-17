import { bytes, encode, isToken } from './auth.mjs'

const enc = new TextEncoder()
export const SYNC_PROOF_PATH = '/__wick-private/enrolled-sync/proof'
export const MAX_SYNC_INTENT_BYTES = 1536

export function proofModeValid(env) {
  return env.NODE_REQUEST_AUTH === undefined || env.NODE_REQUEST_AUTH === 'proof-v1'
}

export function needsDeviceProof(env, node) {
  return env.NODE_REQUEST_AUTH === 'proof-v1' || node?.requiresDeviceProof === true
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
