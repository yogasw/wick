import {joinStepExpiry} from "../../sync/join-policy.ts";
// One explicitly reviewed replacement of an expired restore claim for the
// exact same proof-v1 enrolled recipient. No pairing, live import or retarget
// of the old signed decision; all new source evidence is independently read.
import { bytes, encode, isToken } from './auth.ts'
import type { DatabaseJoinDecision, JoinRecipient, JoinIssueIntent } from './database-join.ts'
import type { JoinSourceEvidence } from '../../sync/logical-policy.ts'
import type { JoinRestoreIntent } from '../../sync/join-r2-restore-policy.ts'
const id = /^[A-Za-z0-9_-]{1,64}$/u,
  hash = /^[a-f0-9]{64}$/u,
  sig = /^[A-Za-z0-9_-]{86}$/u
// Private RPC serialization can reorder object fields. Canonical signing
// still uses explicit order; equality compares every field without granting
// trust to a transport's incidental insertion order.
export function sameSuccessorRecord(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (
    !a ||
    !b ||
    typeof a !== 'object' ||
    typeof b !== 'object' ||
    Array.isArray(a) ||
    Array.isArray(b)
  )
    return false
  const left = a as Record<string, unknown>,
    right = b as Record<string, unknown>
  const fields = Object.keys(left)
  return (
    fields.length === Object.keys(right).length &&
    fields.every((k) => Object.hasOwn(right, k) && sameSuccessorRecord(left[k], right[k]))
  )
}
const exact = sameSuccessorRecord
const deny = () => Error('join_successor_unavailable')
export type JoinSuccessorIntent = {
  kind: 'successor-join'
  workspace: string
  sourceNode: string
  recipientNode: string
  graphId: string
  oldTicketHash: string
  oldDecisionSignature: string
  recipientFingerprint: string
  recoveryFingerprint: string
  newTicketHash: string
  manifestDigest: string
  receiptDigest: string
  generation: 1
  keyEpoch: number
  policyEpoch: number
  sourceRecoveryFingerprint: string
  workspaceRecoveryFingerprint: string
  workspaceRecoveryEnvelopeSHA256: string
  workspaceRecoveryKeyId: string
  expiresAt: number
  restoreExpiresAt: number
}
export function newJoinSuccessorIntent(
  old: DatabaseJoinDecision,
  r: JoinRecipient,
  e: JoinSourceEvidence,
  ticket: string,
  expiresAt: number,
  restoreExpiresAt: number
): JoinSuccessorIntent {
  return {
    kind: 'successor-join',
    workspace: old.workspace,
    sourceNode: old.sourceNode,
    recipientNode: r.nodeId,
    graphId: old.graphId,
    oldTicketHash: old.ticketHash,
    oldDecisionSignature: old.signature,
    recipientFingerprint: r.fingerprint,
    recoveryFingerprint: r.recoveryFingerprint,
    newTicketHash: ticket,
    manifestDigest: e.manifestDigest,
    receiptDigest: e.receiptDigest,
    generation: 1,
    keyEpoch: e.keyEpoch,
    policyEpoch: e.policyEpoch,
    sourceRecoveryFingerprint: e.recoveryFingerprint,
    workspaceRecoveryFingerprint: e.workspaceRecoveryFingerprint!,
    workspaceRecoveryEnvelopeSHA256: e.workspaceRecoveryEnvelopeSHA256!,
    workspaceRecoveryKeyId: e.workspaceRecoveryKeyId!,
    expiresAt,
    restoreExpiresAt
  }
}
export function validJoinSuccessorIntent(
  raw: unknown,
  workspace: string,
  graph: string,
  now: number
): raw is JoinSuccessorIntent {
  const i = raw as JoinSuccessorIntent
  if (!i || typeof i !== 'object' || Array.isArray(i)) return false
  const keys = [
    'kind',
    'workspace',
    'sourceNode',
    'recipientNode',
    'graphId',
    'oldTicketHash',
    'oldDecisionSignature',
    'recipientFingerprint',
    'recoveryFingerprint',
    'newTicketHash',
    'manifestDigest',
    'receiptDigest',
    'generation',
    'keyEpoch',
    'policyEpoch',
    'sourceRecoveryFingerprint',
    'workspaceRecoveryFingerprint',
    'workspaceRecoveryEnvelopeSHA256',
    'workspaceRecoveryKeyId',
    'expiresAt',
    'restoreExpiresAt'
  ]
  return (
    Object.keys(i).length === keys.length &&
    keys.every((k) => Object.hasOwn(i, k)) &&
    i.kind === 'successor-join' &&
    i.workspace === workspace &&
    [i.workspace, i.sourceNode, i.recipientNode].every(
      (v) => typeof v === 'string' && id.test(v)
    ) &&
    i.sourceNode !== i.recipientNode &&
    i.graphId === graph &&
    hash.test(graph) &&
    isToken(i.oldTicketHash) &&
    isToken(i.newTicketHash) &&
    i.oldTicketHash !== i.newTicketHash &&
    typeof i.oldDecisionSignature === 'string' &&
    sig.test(i.oldDecisionSignature) &&
    isToken(i.recipientFingerprint) &&
    [
      i.recoveryFingerprint,
      i.manifestDigest,
      i.receiptDigest,
      i.sourceRecoveryFingerprint,
      i.workspaceRecoveryFingerprint,
      i.workspaceRecoveryEnvelopeSHA256
    ].every((x) => typeof x === 'string' && hash.test(x)) &&
    i.generation === 1 &&
    Number.isSafeInteger(i.keyEpoch) &&
    i.keyEpoch > 1 &&
    i.keyEpoch <= 0xffffffff &&
    Number.isSafeInteger(i.policyEpoch) &&
    i.policyEpoch > 1 &&
    typeof i.workspaceRecoveryKeyId === 'string' &&
    /^rb-data-[a-f0-9]{64}$/u.test(i.workspaceRecoveryKeyId) &&
    Number.isSafeInteger(i.expiresAt) &&
    i.expiresAt > now &&
    i.expiresAt <= now + 302000 &&
    Number.isSafeInteger(i.restoreExpiresAt) &&
    i.restoreExpiresAt > i.expiresAt + 1800000 &&
    i.restoreExpiresAt <= now + 4 * 60 * 60_000 + 2000
  )
}
export function successorPasskeyFields(i: JoinSuccessorIntent) {
  return [
    i.kind,
    i.workspace,
    i.sourceNode,
    i.recipientNode,
    i.graphId,
    i.oldTicketHash,
    i.oldDecisionSignature,
    i.recipientFingerprint,
    i.recoveryFingerprint,
    i.newTicketHash,
    i.manifestDigest,
    i.receiptDigest,
    i.generation,
    i.keyEpoch,
    i.policyEpoch,
    i.sourceRecoveryFingerprint,
    i.workspaceRecoveryFingerprint,
    i.workspaceRecoveryEnvelopeSHA256,
    i.workspaceRecoveryKeyId,
    i.expiresAt,
    i.restoreExpiresAt
  ]
}
export function matchesSuccessorScope(
  i: JoinSuccessorIntent,
  old: DatabaseJoinDecision,
  r: JoinRecipient,
  e: JoinSourceEvidence,
  now: number
) {
  return (
    validJoinSuccessorIntent(i, old.workspace, old.graphId, now) &&
    old.strategy === 'logical-merge' &&
    old.dataset === 'all' &&
    old.expiresAt <= now &&
    i.keyEpoch > old.keyEpoch &&
    i.manifestDigest !== old.manifestDigest &&
    i.receiptDigest !== old.receiptDigest &&
    e.workspace === old.workspace &&
    e.sourceNode === old.sourceNode &&
    e.graphId === old.graphId &&
    e.dataset === 'all' &&
    e.generation === 1 &&
    exact(i, newJoinSuccessorIntent(old, r, e, i.newTicketHash, i.expiresAt, i.restoreExpiresAt))
  )
}
export function successorIssue(i: JoinSuccessorIntent): JoinIssueIntent {
  return {
    workspace: i.workspace,
    sourceNode: i.sourceNode,
    dataset: 'all',
    strategy: 'logical-merge',
    graphId: i.graphId,
    ticketHash: i.newTicketHash,
    expiresAt: i.expiresAt
  }
}
export function successorDecisionMatches(i: JoinSuccessorIntent, d: DatabaseJoinDecision) {
  const x = successorIssue(i)
  return (
    Object.entries(x).every(([k, v]) => d[k as keyof DatabaseJoinDecision] === v) &&
    d.manifestDigest === i.manifestDigest &&
    d.receiptDigest === i.receiptDigest &&
    d.generation === i.generation &&
    d.keyEpoch === i.keyEpoch
  )
}
export function successorRestore(i: JoinSuccessorIntent): JoinRestoreIntent {
  return {
    kind: 'r2-existing-baseline',
    workspace: i.workspace,
    graphId: i.graphId,
    ticketHash: i.newTicketHash,
    sourceNode: i.sourceNode,
    recipientNode: i.recipientNode,
    sourceRecoveryFingerprint: i.sourceRecoveryFingerprint,
    recipientFingerprint: i.recipientFingerprint,
    recipientRecoveryFingerprint: i.recoveryFingerprint,
    dataset: 'all',
    manifestDigest: i.manifestDigest,
    receiptDigest: i.receiptDigest,
    generation: i.generation,
    keyEpoch: i.keyEpoch,
    policyEpoch: i.policyEpoch,
    expiresAt: i.restoreExpiresAt,
    workspaceRecoveryFingerprint: i.workspaceRecoveryFingerprint,
    workspaceRecoveryEnvelopeSHA256: i.workspaceRecoveryEnvelopeSHA256,
    workspaceRecoveryKeyId: i.workspaceRecoveryKeyId
  }
}
export type JoinSuccessorBody = {
  version: 1
  audience: 'wick-control-plane-join-successor-v1'
  workspace: string
  graphId: string
  sourceNode: string
  recipientNode: string
  recipientFingerprint: string
  recoveryFingerprint: string
  oldTicketHash: string
  oldDecisionSignature: string
  decision: DatabaseJoinDecision
  policyEpoch: number
  sourceRecoveryFingerprint: string
  workspaceRecoveryFingerprint: string
  workspaceRecoveryEnvelopeSHA256: string
  workspaceRecoveryKeyId: string
  restoreExpiresAt: number
  issuedAt: number
  expiresAt: number
}
export type SignedJoinSuccessor = { body: JoinSuccessorBody; signature: string }
const domain = 'wick/control-plane/join-successor/v1\0'
export function joinSuccessorBody(
  i: JoinSuccessorIntent,
  d: DatabaseJoinDecision,
  issuedAt: number
): JoinSuccessorBody {
  if (
    !successorDecisionMatches(i, d) ||
    !validJoinSuccessorIntent(i, i.workspace, i.graphId, issuedAt)
  )
    throw deny()
  const decision = {
    workspace: d.workspace,
    sourceNode: d.sourceNode,
    dataset: d.dataset,
    strategy: d.strategy,
    manifestDigest: d.manifestDigest,
    receiptDigest: d.receiptDigest,
    generation: d.generation,
    keyEpoch: d.keyEpoch,
    graphId: d.graphId,
    ticketHash: d.ticketHash,
    expiresAt: d.expiresAt,
    signature: d.signature
  }
  return {
    version: 1,
    audience: 'wick-control-plane-join-successor-v1',
    workspace: i.workspace,
    graphId: i.graphId,
    sourceNode: i.sourceNode,
    recipientNode: i.recipientNode,
    recipientFingerprint: i.recipientFingerprint,
    recoveryFingerprint: i.recoveryFingerprint,
    oldTicketHash: i.oldTicketHash,
    oldDecisionSignature: i.oldDecisionSignature,
    decision,
    policyEpoch: i.policyEpoch,
    sourceRecoveryFingerprint: i.sourceRecoveryFingerprint,
    workspaceRecoveryFingerprint: i.workspaceRecoveryFingerprint,
    workspaceRecoveryEnvelopeSHA256: i.workspaceRecoveryEnvelopeSHA256,
    workspaceRecoveryKeyId: i.workspaceRecoveryKeyId,
    restoreExpiresAt: i.restoreExpiresAt,
    issuedAt,
    expiresAt: joinStepExpiry(issuedAt)
  }
}
export async function signJoinSuccessor(
  i: JoinSuccessorIntent,
  d: DatabaseJoinDecision,
  key: CryptoKey,
  now: number
) {
  const body = joinSuccessorBody(i, d, now)
  const signature = encode(
    new Uint8Array(
      await crypto.subtle.sign(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        new TextEncoder().encode(domain + JSON.stringify(body))
      )
    )
  )
  return { body, signature }
}
export async function verifyJoinSuccessor(
  s: SignedJoinSuccessor,
  i: JoinSuccessorIntent,
  d: DatabaseJoinDecision,
  key: CryptoKey
) {
  try {
    return (
      exact(s.body, joinSuccessorBody(i, d, s.body.issuedAt)) &&
      typeof s.signature === 'string' &&
      sig.test(s.signature) &&
      bytes(s.signature).length === 64 &&
      encode(bytes(s.signature)) === s.signature &&
      (await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        bytes(s.signature),
        new TextEncoder().encode(domain + JSON.stringify(joinSuccessorBody(i, d, s.body.issuedAt)))
      ))
    )
  } catch {
    return false
  }
}
