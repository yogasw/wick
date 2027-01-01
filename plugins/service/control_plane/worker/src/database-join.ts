import {joinCeremonyExpiryOK} from "../../sync/join-policy.ts";
import type { JoinRestoreRowObservation } from '../../sync/join-restore-observation.ts';
// Database join authorization lives behind a private service binding. A
// pairing ticket is an opaque reference to one signed authority decision;
// neither the token nor the registry contains a recovery private key.
import {bytes,encode,isToken} from './auth.ts'
import type {NodeRecord,Store,WorkerEnv} from './types.ts'

const identifier = /^[a-zA-Z0-9_-]{1,64}$/
const hash = /^[a-f0-9]{64}$/
const graph = /^[a-f0-9]{64}$/
const signature = /^[a-zA-Z0-9_-]{86}$/
const PUBLIC_BYTES = 1216

export type DatabaseJoinStrategy = "empty-bootstrap" | "logical-merge"

export interface DatabaseJoinDecision {
  workspace: string
  sourceNode: string
  dataset: string
  strategy: DatabaseJoinStrategy
  manifestDigest: string
  receiptDigest: string
  generation: number
  keyEpoch: number
  graphId: string
  ticketHash: string
  expiresAt: number
  signature: string
}

export interface JoinIssueIntent {
  workspace: string
  sourceNode: string
  dataset: string
  strategy: DatabaseJoinStrategy
  graphId: string
  ticketHash: string
  expiresAt: number
}

export interface JoinRecipient {
  nodeId: string
  fingerprint: string
  recoveryPublic: string
  recoveryFingerprint: string
}

// Resume is an entirely new owner ceremony for an already claimed invitation.
 // The original ticket, decision, device signing key and recovery key stay fixed.
export interface JoinResumeIntent {
 kind:'resume-join'
 workspace:string
 sourceNode:string
 recipientNode:string
 graphId:string
 ticketHash:string
 decisionSignature:string
 recipientFingerprint:string
 recoveryFingerprint:string
 receiptDigest:string
 expiresAt:number
}
export function resumeJoinIntent(d:DatabaseJoinDecision,r:JoinRecipient,expiresAt:number):JoinResumeIntent{
 return {kind:'resume-join',workspace:d.workspace,sourceNode:d.sourceNode,recipientNode:r.nodeId,graphId:d.graphId,ticketHash:d.ticketHash,decisionSignature:d.signature,recipientFingerprint:r.fingerprint,recoveryFingerprint:r.recoveryFingerprint,receiptDigest:d.receiptDigest,expiresAt}
}
export function validResumeJoinIntent(raw:unknown,workspace:string,graphId:string,now:number):raw is JoinResumeIntent{
 if(!raw||typeof raw!=='object'||Array.isArray(raw))return false
 const i=raw as JoinResumeIntent,keys=['kind','workspace','sourceNode','recipientNode','graphId','ticketHash','decisionSignature','recipientFingerprint','recoveryFingerprint','receiptDigest','expiresAt']
 return Object.keys(i).length===keys.length&&keys.every(k=>Object.hasOwn(i,k))&&i.kind==='resume-join'&&i.workspace===workspace&&identifier.test(i.workspace)&&identifier.test(i.sourceNode)&&identifier.test(i.recipientNode)&&i.sourceNode!==i.recipientNode&&i.graphId===graphId&&graph.test(i.graphId)&&isToken(i.ticketHash)&&signature.test(i.decisionSignature)&&isToken(i.recipientFingerprint)&&hash.test(i.recoveryFingerprint)&&hash.test(i.receiptDigest)&&joinCeremonyExpiryOK(i.expiresAt,now)
}
export function sameResumeJoinIntent(i:JoinResumeIntent,d:DatabaseJoinDecision,r:JoinRecipient):boolean{
 return JSON.stringify(resumeJoinIntent(d,r,i.expiresAt))===JSON.stringify(i)
}
export type JoinResumeStatus={
  state:'awaiting-authority'|'awaiting-recovery-proof'|'awaiting-artifact'|'resume-required';
  sourceTrustExpiresAt:number|null;
  resumeAvailable:boolean;
  // Private display observation from the same exact claim transaction, never a permit.
  restoreNoPermit?:true;
  successorRestorePending?:true;
  restoreRowObservation?:JoinRestoreRowObservation;
  // Private candidate; only current evidence can make this an owner action.
  restoreRenewalCandidate?:import('../../sync/join-r2-restore-policy.ts').JoinRestoreRenewalScope;
  restoreSourceEvidence?:import('../../sync/logical-policy.ts').JoinSourceEvidence|null;
}
export interface JoinOwnerProof {jwt:string;origin:string;joinPasskey?:{label:string;nonce:string;assertion:unknown};autoApprove?:import('../../sync/join-policy.ts').JoinAutoApproveWindow}
/** Machine-initiated Join resume inside the owner's auto-approve window (no owner JWT). */
export type JoinAutoProof = {autoApprove:true}
export const isJoinAutoProof=(p:unknown):p is JoinAutoProof=>!!p&&typeof p==='object'&&!Array.isArray(p)&&Object.keys(p).length===1&&(p as JoinAutoProof).autoApprove===true

export interface DatabaseJoinAuthority {
  readiness(): Promise<unknown>
  successorCandidate?(decision:DatabaseJoinDecision,recipient:JoinRecipient):
    Promise<import("../../sync/logical-policy.ts").JoinSourceEvidence|null>
  recoverSuccessor?(decision:DatabaseJoinDecision,recipient:JoinRecipient):Promise<{intent:
      import("./join-successor.ts").JoinSuccessorIntent;
      signed:import("./join-successor.ts").SignedJoinSuccessor}|null>
  issueSuccessor?(intent:import("./join-successor.ts").JoinSuccessorIntent,decision:DatabaseJoinDecision,recipient:
    JoinRecipient,proof:JoinOwnerProof):Promise<import("./join-successor.ts").SignedJoinSuccessor>
  sourceTrustFor?(decision:DatabaseJoinDecision):Promise<import("./join-token.ts").SignedSourceJoinTrust>
  // The service independently verifies the original owner ceremony and
  // current source custody/committed receipt before signing this decision.
  issue(intent: JoinIssueIntent, ownerProof: JoinOwnerProof): Promise<unknown>
  // Independently verify the decision's signature, live policy, exact
  // enrolled recipient proof and idempotently queue new artifact creation.
  // Never return a storage grant, plaintext or recovery private key here.
  queueJoin(decision: DatabaseJoinDecision, recipient: JoinRecipient): Promise<unknown>
  resumeStatus?(decision:DatabaseJoinDecision,recipient:JoinRecipient):Promise<JoinResumeStatus>
  resume?(intent:JoinResumeIntent,decision:DatabaseJoinDecision,recipient:JoinRecipient,proof:JoinOwnerProof|JoinAutoProof):Promise<unknown>
}
export interface PendingDatabaseJoin {
  decision: DatabaseJoinDecision
  enrolledNodeId: string
  enrolledFingerprint: string
  recipient?: JoinRecipient
  state: 'awaiting-recovery-key' | 'awaiting-authority' | 'awaiting-recovery-proof' | 'awaiting-artifact' | 'expired'
}
const key = (nodeId:string) => 'database-join:' + nodeId

export function joinAuthority(env:WorkerEnv): DatabaseJoinAuthority|null {
  const binding=env.DATABASE_JOIN_AUTHORITY
  // Deliberately not implied by ordinary sync, pairing or metadata bindings.
  if (env.GATE_DATABASE_JOIN_ENABLED !== 'true' || typeof env.JOIN_REVOKER?.revokeNode!=='function' || env.GATE_JOIN_CHALLENGE_INGRESS_ENABLED !== 'true' || env.ENROLLED_SYNC_CHUNK_IDENTITY !== 'true' ||
      !env.DATABASE_JOIN_CHALLENGE || !['challengeSource','challengeRecipient','offerChallenge','answerChallenge'].every(k=>typeof (env.DATABASE_JOIN_CHALLENGE as any)[k]==='function') ||
      env.NODE_REQUEST_AUTH !== 'proof-v1' ||
      typeof env.SYNC_AUTHORITY_GRAPH_ID !== 'string' ||
      !graph.test(env.SYNC_AUTHORITY_GRAPH_ID) ||
      env.SYNC_AUTHORITY_STATUS_MODE !== 'production' ||
      env.GATE_CHUNK_INGRESS_ENABLED !== 'true' ||
      env.GATE_KEY_ENVELOPE_INGRESS_ENABLED !== 'true' ||
      !env.CHUNK_COORDINATOR || !env.CHUNK_RECIPIENT_COORDINATOR ||
      !env.KEY_ENVELOPE_PUBLISHER || !env.KEY_ENVELOPE_RECIPIENT ||
      typeof binding?.readiness !== 'function' || typeof binding?.issue !== 'function' || typeof binding?.queueJoin !== 'function') return null
  return binding
}

// Readiness is explicit for each strategy; a bootstrap-capable service must
// never be taken to imply logical reconciliation capability.
export function joinStrategyReady(raw:unknown, graphId:string, strategy:DatabaseJoinStrategy):boolean {
  if (!raw || typeof raw!=='object' || Array.isArray(raw)) return false
  const r=raw as Record<string,unknown>
  const fields=['graphId','emptyBootstrap','logicalMerge']
  return Object.keys(r).length===fields.length && fields.every(k=>Object.hasOwn(r,k)) &&
    r.graphId===graphId && typeof r.emptyBootstrap==='boolean' && typeof r.logicalMerge==='boolean' &&
    (strategy==='empty-bootstrap' ? r.emptyBootstrap===true : r.logicalMerge===true)
}

export function parseJoinDecision(raw:unknown, intent:JoinIssueIntent): DatabaseJoinDecision|null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const d=raw as DatabaseJoinDecision
  const fields=['workspace','sourceNode','dataset','strategy','manifestDigest','receiptDigest','generation','keyEpoch','graphId','ticketHash','expiresAt','signature']
  if (Object.keys(d).length!==fields.length || !fields.every(k=>Object.hasOwn(d,k)) ||
      d.workspace!==intent.workspace || d.sourceNode!==intent.sourceNode || d.dataset!==intent.dataset || d.strategy!==intent.strategy ||
      d.graphId!==intent.graphId || d.ticketHash!==intent.ticketHash || d.expiresAt!==intent.expiresAt ||
      typeof d.manifestDigest!=='string' || !hash.test(d.manifestDigest) ||
      typeof d.receiptDigest!=='string' || !hash.test(d.receiptDigest) ||
      !Number.isSafeInteger(d.generation) || d.generation<1 ||
      !Number.isSafeInteger(d.keyEpoch) || d.keyEpoch<1 || d.keyEpoch>0xffffffff ||
      typeof d.signature!=='string' || !signature.test(d.signature)) return null
  try {
    if (encode(bytes(d.signature))!==d.signature || bytes(d.signature).length!==64) return null
  } catch {return null}
  return {...d}
}

export function joinSourceLive(tx:Store, sourceNode:string): boolean {
  if (!identifier.test(sourceNode)) return false
  const source=tx.get<NodeRecord>('node:'+sourceNode)
  return !!source && source.revokedAt===null && source.requiresDeviceProof===true && source.lastSeen!==null
}

// Owner-authorized successor changes only the active claim pointer. Keep the
// exact previously signed decision and recipient as immutable private history.
export function replaceJoinWithSuccessor(
  tx: Store,
  old: PendingDatabaseJoin,
  next: DatabaseJoinDecision,
  ref: {
    oldTicketHash: string
    newTicketHash: string
    expiresAt: number
    restoreExpiresAt: number
  },
): boolean {
  const current = readJoin(tx, old.enrolledNodeId),
    node = tx.get<NodeRecord>('node:' + old.enrolledNodeId)
  if (
    !old.recipient ||
    !current ||
    JSON.stringify(current) !== JSON.stringify(old) ||
    !node ||
    node.revokedAt !== null ||
    node.requiresDeviceProof !== true ||
    node.fingerprint !== old.enrolledFingerprint ||
    !joinSourceLive(tx, old.decision.sourceNode) ||
    next.workspace !== old.decision.workspace ||
    next.sourceNode !== old.decision.sourceNode ||
    next.graphId !== old.decision.graphId ||
    next.strategy !== old.decision.strategy ||
    next.dataset !== old.decision.dataset ||
    next.ticketHash === old.decision.ticketHash ||
    next.ticketHash !== ref.newTicketHash ||
    old.decision.ticketHash !== ref.oldTicketHash
  )
    return false
  const hx = 'database-join-history:' + old.enrolledNodeId + ':' + old.decision.ticketHash
  if (tx.get(hx)) return false
  tx.put(hx, old)
  tx.put(key(old.enrolledNodeId), {
    ...old,
    decision: next,
    state: 'awaiting-authority',
  } satisfies PendingDatabaseJoin)
  tx.remove('join-match-recheck:' + old.enrolledNodeId)
  tx.put('database-join-successor:' + old.enrolledNodeId, {
    ...ref,
    fingerprint: old.enrolledFingerprint,
  })
  return true
}
export function recordJoin(tx:Store, node:NodeRecord, decision:DatabaseJoinDecision): boolean {
  const source=tx.get<NodeRecord>('node:'+decision.sourceNode)
  if (node.id===decision.sourceNode || node.fingerprint===source?.fingerprint || !joinSourceLive(tx,decision.sourceNode) || tx.get(key(node.id))) return false
  tx.put(key(node.id),{decision,enrolledNodeId:node.id,enrolledFingerprint:node.fingerprint,state:'awaiting-recovery-key'} satisfies PendingDatabaseJoin)
  return true
}

// Keep state bounded to currently enrolled devices; private authority
// independently enforces the same revocations on any queued artifact.
export function revokeJoin(tx:Store,nodeId:string):void {
  for (const [recordKey,record] of tx.list<PendingDatabaseJoin>('database-join:',201)) {
    if (record.enrolledNodeId===nodeId || record.decision.sourceNode===nodeId) {tx.remove(recordKey);
        tx.remove('join-match-recheck:'+record.enrolledNodeId);
        tx.remove('database-join-successor:'+record.enrolledNodeId);
        tx.remove('database-join-successor-review:'+record.enrolledNodeId)}
  }
}

export function readJoin(tx:Store,nodeId:string):PendingDatabaseJoin|undefined {
  return tx.get<PendingDatabaseJoin>(key(nodeId))
}

// Recovery key bytes are bound by the existing signed heartbeat. Possession
// of the corresponding hybrid recovery private key must additionally be
// challenged/verified by the authority before granting artifact retrieval.
export async function parseRecoveryPublic(raw:unknown):Promise<{recoveryPublic:string,recoveryFingerprint:string}|null> {
  if (typeof raw!=='string' || raw.length!==1622 || !/^[A-Za-z0-9_-]+$/.test(raw)) return null
  try {
    const b=bytes(raw)
    if (b.length!==PUBLIC_BYTES || encode(b)!==raw) return null
    const sha=new Uint8Array(await crypto.subtle.digest('SHA-256',b))
    return {recoveryPublic:raw,recoveryFingerprint:Array.from(sha,x=>x.toString(16).padStart(2,'0')).join('')}
  } catch {return null}
}

export function claimJoin(tx:Store,node:NodeRecord,publicKey:{recoveryPublic:string,recoveryFingerprint:string},now:number):PendingDatabaseJoin|null {
  const pending=readJoin(tx,node.id)
  if (!pending || pending.enrolledFingerprint!==node.fingerprint || node.revokedAt!==null ||
      !node.requiresDeviceProof || !joinSourceLive(tx,pending.decision.sourceNode)) return null
  const recipient={nodeId:node.id,fingerprint:node.fingerprint,...publicKey}
  if (pending.recipient) {
    if (JSON.stringify(pending.recipient)!==JSON.stringify(recipient)) return null
    return pending
  }
  if (pending.decision.expiresAt<=now || !isToken(recipient.fingerprint)) return null
  const next:PendingDatabaseJoin={...pending,recipient,state:'awaiting-authority'}
  tx.put(key(node.id),next)
  return next
}

export function acknowledgeJoin(tx:Store,nodeId:string,pending:PendingDatabaseJoin,result:unknown): boolean {
  const live=tx.get<NodeRecord>('node:'+nodeId)
  const current=readJoin(tx,nodeId)
  if (!live || live.revokedAt!==null || !current || JSON.stringify(current)!==JSON.stringify(pending) ||
      !joinSourceLive(tx,pending.decision.sourceNode) || !pending.recipient ||
      !result || typeof result!=='object') return false
  const r=result as Record<string,unknown>
  const fields=['status','ticketHash','nodeId','recoveryFingerprint','receiptDigest']
  if (Object.keys(r).length!==fields.length || !fields.every(k=>Object.hasOwn(r,k)) ||
      !['queued','challenged','expired'].includes(String(r.status)) || r.ticketHash!==pending.decision.ticketHash || r.nodeId!==nodeId ||
      r.recoveryFingerprint!==pending.recipient.recoveryFingerprint || r.receiptDigest!==pending.decision.receiptDigest) return false
  tx.put(key(nodeId),{...pending,state:r.status==='queued'?'awaiting-artifact':r.status==='expired'?'expired':'awaiting-recovery-proof'} satisfies PendingDatabaseJoin)
  return true
}
