import { fetchAccessKeys, OWNER_REAUTH, sameOriginMutation, signCommand, verifyOwner } from './auth.ts'
import type { FetchKeys, SignedCommandFields } from './auth.ts'
import type { WorkerEnv } from './types.ts'

export type SignerAnswer = string | { refused: typeof OWNER_REAUTH } | null

const id = /^[A-Za-z0-9_-]{1,64}$/
const randomId = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const fields = ['connectorId', 'expiresAt', 'id', 'issuedAt', 'kind', 'nodeId', 'order', 'revision', 'workspace']
const requiresRevision = new Set(['connector.add', 'connector.configure'])
const kinds = new Set([...requiresRevision, 'connector.pause', 'connector.remove'])
const exactFields = (value: object, keys: string[]) => Object.keys(value).length === keys.length &&
  keys.every((key) => Object.hasOwn(value, key))
const ident = (value: unknown): value is string => typeof value === 'string' && id.test(value)
const maxLifetimeMs = 120_000
const transportSkewMs = 5_000
const maxTokenAgeSeconds = 60

function validProposal(proposal: unknown, env: WorkerEnv, current: number): proposal is SignedCommandFields {
  if (proposal == null || typeof proposal !== 'object' || Array.isArray(proposal) ||
      !exactFields(proposal, fields)) return false
  const { workspace, nodeId, id, kind, connectorId, revision, issuedAt, expiresAt, order } = proposal as Record<string, unknown>
  const time = (value: unknown): value is number => Number.isSafeInteger(value)
  return ident(workspace) && workspace === env.WORKSPACE_ID &&
    ident(nodeId) && typeof id === 'string' && randomId.test(id) && kinds.has(kind as string) && ident(connectorId) &&
    (requiresRevision.has(kind as string) ? ident(revision) : revision === null) &&
    time(order) && order > 0 &&
    time(issuedAt) && issuedAt <= current + transportSkewMs && issuedAt >= current - transportSkewMs &&
    time(expiresAt) && expiresAt - issuedAt > 0 && expiresAt - issuedAt <= maxLifetimeMs &&
    expiresAt > current && expiresAt <= current + maxLifetimeMs
}

// Answers: a signature, {refused: OWNER_REAUTH} when the Access proof itself
// is rejected (the owner must sign in again), or null for every other refusal
// (signer disabled, malformed proof, invalid or clock-skewed proposal, origin
// mismatch, Access keys unavailable). The Registry maps null to 503.
export async function signPrivateCommand(proposal: unknown, proof: unknown, env: WorkerEnv,
  { now = Date.now, fetchKeys = fetchAccessKeys }: { now?: () => number, fetchKeys?: FetchKeys } = {}): Promise<SignerAnswer> {
  // The RPC service deploy owns this configuration independently of Registry.
  if (env.COMMAND_SIGNER_ENABLED !== 'true' || proof == null || typeof proof !== 'object' ||
      Array.isArray(proof) || !exactFields(proof, ['jwt', 'origin']) ||
      !('jwt' in proof) || !('origin' in proof) || typeof proof.jwt !== 'string' || !proof.jwt || proof.jwt.length > 16_384 ||
      typeof proof.origin !== 'string' || !proof.origin || proof.origin.length > 256 ||
      !validProposal(proposal, env, now())) return null
  const request = new Request('https://signer.invalid/', { headers: {
    'cf-access-jwt-assertion': proof.jwt, origin: proof.origin,
  } })
  if (!sameOriginMutation(request, env)) return null
  let keysUnavailable = false
  const keys: FetchKeys = async (team, refresh) => {
    try {
      return await fetchKeys(team, refresh)
    } catch (err) {
      keysUnavailable = true
      throw err
    }
  }
  if (!await verifyOwner(request, env, { now, fetchKeys: keys, maxTokenAgeSeconds })) {
    return keysUnavailable ? null : { refused: OWNER_REAUTH }
  }
  if (!validProposal(proposal, env, now())) return null
  return signCommand(proposal, env)
}
