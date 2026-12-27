import test from 'node:test'
import assert from 'node:assert/strict'
import { createPrivateDatabaseJoinAuthority } from './database-join-authority.ts'
import { createJoinR2RestorePolicy } from './join-r2-restore-policy.ts'
import type { JoinRestoreIntent } from './join-r2-restore-policy.ts'
import {
  newJoinSuccessorIntent,
  successorRestore,
  verifyJoinSuccessor,
} from '../worker/src/join-successor.ts'
import {
  replaceJoinWithSuccessor,
  readJoin,
  parseRecoveryPublic,
} from '../worker/src/database-join.ts'
import type {
  DatabaseJoinDecision,
  JoinRecipient,
  PendingDatabaseJoin,
} from '../worker/src/database-join.ts'
import { encode, token } from '../worker/src/auth.ts'
import { physicalHex } from './physical-delta-policy.ts'
import type { Store, NodeRecord } from '../worker/src/types.ts'
const H = (v: string) => v.repeat(64),
  eq = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
test('one fresh exact reviewed successor on same enrolled recipient; old expired claim immutable; new possession then exact R2 permit, no second owner prompt',
  async () => {
  const map = new Map<string, unknown>(),
    store = {
      atomic: (fn) => fn(store),
      get: (k) => map.get(k),
      put: (k, v) => map.set(k, v),
      remove: (k) => map.delete(k),
      list: (prefix, limit = 1000) =>
        [...map].filter(([k]) => k.startsWith(prefix)).slice(0, limit),
    } as Store
  const keys = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
    'sign',
    'verify',
  ])
  let clock = 1_798_080_000_000,
    live = true,
    owner = true,
    advanced = false,
    ownerCalls = 0,
    restoreOwnerCalls = 0
  const rpub = await parseRecoveryPublic(encode(crypto.getRandomValues(new Uint8Array(1216))))
  assert.ok(rpub)
  const r: JoinRecipient = { nodeId: 'light', fingerprint: token(), ...rpub },
    w = 'lab',
    source = 'kilo',
    graphId = H('a')
  const oldEvidence = {
    workspace: w,
    sourceNode: source,
    dataset: 'all',
    graphId,
    manifestDigest: H('1'),
    receiptDigest: H('2'),
    generation: 1,
    keyEpoch: 1,
    policyEpoch: 1,
    recoveryFingerprint: H('b'),
    workspaceRecoveryFingerprint: H('c'),
    workspaceRecoveryEnvelopeSHA256: H('d'),
    workspaceRecoveryKeyId: 'old-key',
  }
  const newEvidence = {
    ...oldEvidence,
    manifestDigest: H('3'),
    receiptDigest: H('4'),
    keyEpoch: 3,
    policyEpoch: 3,
    workspaceRecoveryKeyId: 'rb-data-' + H('5'),
    workspaceRecoveryEnvelopeSHA256: H('6'),
  }
  const current = () => (advanced ? newEvidence : oldEvidence)
  const base = (d: DatabaseJoinDecision) => ({
    manifestDigest: d.manifestDigest,
    receiptDigest: d.receiptDigest,
    generation: d.generation,
    keyEpoch: d.keyEpoch,
  })
  const node = (id: string, fingerprint: string) =>
    ({
      id,
      label: id,
      platform: 'linux',
      fingerprint,
      tokenHash: null,
      sequence: 0,
      createdAt: clock,
      lastSeen: clock,
      revokedAt: null,
      version: null,
      requiresDeviceProof: true,
    }) satisfies NodeRecord
  store.put('node:' + source, node(source, token()))
  store.put('node:' + r.nodeId, node(r.nodeId, r.fingerprint))
  let policy: ReturnType<typeof createJoinR2RestorePolicy>
  const sign = async (body: string) =>
    encode(
      new Uint8Array(
        await crypto.subtle.sign(
          { name: 'ECDSA', hash: 'SHA-256' },
          keys.privateKey,
          new TextEncoder().encode(body),
        ),
      ),
    )
  const verifyRecipient = async (d: DatabaseJoinDecision, recipient: JoinRecipient) =>
    live &&
    eq(readJoin(store, r.nodeId)?.decision, d) &&
    eq(readJoin(store, r.nodeId)?.recipient, recipient)
  const auth = (action: string, actor: string, reference: string) =>
    JSON.stringify({ action, workspace: w, actor_node: actor, reference })
  const authority = createPrivateDatabaseJoinAuthority({
    store,
    graphId,
    signingKey: keys.privateKey,
    verificationKey: keys.publicKey,
    now: () => clock,
    strategyReady: async () => true,
    verifyOwner: async () => true,
    verifiedSource: async (_i, expected) =>
      live &&
      (!expected ||
        Object.entries(base(expected as DatabaseJoinDecision)).every(
          ([k, v]) => current()[k as keyof typeof oldEvidence] === v,
        ))
        ? { ...base(current() as DatabaseJoinDecision), restoreEvidence: current() }
        : null,
    verifyRecipient,
    authenticateChallenge: async (_w, _a, i, c) => i === c,
    observeRestoreRow: (tx, d, r) => policy.ownerRowObservation(tx, d, r),
    successorPreview: (d, r) => policy.successorPreviewEvidence(d, r),
    successorCurrent: async () => (advanced && live ? newEvidence : null),
    verifySuccessorOwner: async () => {
      ownerCalls++
      return owner
    },
    signSuccessorSourceTrust: async (d, _old, r) => ({
      claims: {
        decision: d,
        pins: {
          joinPublicDER: 'fixture',
          ownerPublicDER: 'fixture2',
          receiptPublicDER: 'fixture3',
          remotePublicDER: 'fixture4',
        },
        sourceRecoveryFingerprint: newEvidence.recoveryFingerprint,
        origin: 'https://machine.example',
        issuedAt: clock,
        expiresAt: clock + 30 * 60_000,
        resume: {
          recipientNode: r.nodeId,
          recipientFingerprint: r.fingerprint,
          recoveryFingerprint: r.recoveryFingerprint,
        },
      },
      signature: 'fixture',
    }),
  })
  policy = createJoinR2RestorePolicy({
    store,
    workspace: w,
    graphId,
    now: () => clock,
    workspaceRecoveryEnabled: true,
    verifyOwner: async () => {
      restoreOwnerCalls++
      return true
    },
    signPermit: sign,
    authenticatePoll: async (_w, _a, c) => c === 'poll',
    verifiedPossession: (d, r) => authority.verifiedPossession(d, r),
    live: async () => live,
    sourceEvidence: async () => (live ? current() : null),
    authenticate: async () => true,
    committedChunk: async () => false,
    rewrapWorkspace: async () => ({
      body: crypto.getRandomValues(new Uint8Array(1400)),
      schemaDigest: H('7'),
    }),
    successorRestore: (actor, ticket) => authority.successorRestoreAuthorization(actor, ticket),
  })
  const old = (await authority.issue(
    {
      workspace: w,
      sourceNode: source,
      dataset: 'all',
      strategy: 'logical-merge',
      graphId,
      ticketHash: token(),
      expiresAt: clock + 300000,
    },
    { jwt: 'owner', origin: 'owner' },
  )) as DatabaseJoinDecision
  const oldPending = {
    decision: old,
    enrolledNodeId: r.nodeId,
    enrolledFingerprint: r.fingerprint,
    recipient: r,
    state: 'awaiting-recovery-proof',
  } satisfies PendingDatabaseJoin
  store.put('database-join:' + r.nodeId, oldPending)
  await authority.queueJoin(old, r)
  async function possess(d: DatabaseJoinDecision) {
    const challenge = await authority.challengeSource(
      w,
      source,
      auth('join_challenge_source', source, 'next'),
    )
    assert.ok(challenge)
    assert.deepEqual(challenge.decision, d)
    const response = encode(crypto.getRandomValues(new Uint8Array(32))),
      raw = JSON.stringify({
        scope: challenge.scope,
        ciphertext: encode(crypto.getRandomValues(new Uint8Array(1300))),
        responseSHA256: await physicalHex(Buffer.from(response, 'base64url')),
      })
    await authority.offerChallenge(
      w,
      source,
      raw,
      auth('join_challenge_offer', source, await physicalHex(raw)),
    )
    const got = await authority.challengeRecipient(
      w,
      r.nodeId,
      auth('join_challenge_recipient', r.nodeId, d.ticketHash),
      d.ticketHash,
    )
    assert.ok(got)
    assert.deepEqual(got.decision, d)
    const answer = JSON.stringify({ scope: got.scope, response })
    await authority.answerChallenge(
      w,
      r.nodeId,
      answer,
      auth('join_challenge_answer', r.nodeId, await physicalHex(answer)),
    )
  }
  await possess(old)
  const oldRestore: JoinRestoreIntent = {
    kind: 'r2-existing-baseline',
    workspace: w,
    graphId,
    ticketHash: old.ticketHash,
    sourceNode: source,
    recipientNode: r.nodeId,
    sourceRecoveryFingerprint: oldEvidence.recoveryFingerprint,
    recipientFingerprint: r.fingerprint,
    recipientRecoveryFingerprint: r.recoveryFingerprint,
    dataset: 'all',
    manifestDigest: old.manifestDigest,
    receiptDigest: old.receiptDigest,
    generation: 1,
    keyEpoch: 1,
    policyEpoch: 1,
    expiresAt: clock + 300000,
    workspaceRecoveryFingerprint: oldEvidence.workspaceRecoveryFingerprint,
    workspaceRecoveryEnvelopeSHA256: oldEvidence.workspaceRecoveryEnvelopeSHA256,
    workspaceRecoveryKeyId: oldEvidence.workspaceRecoveryKeyId,
  }
  await policy.approve(oldRestore, old, r, {})
  const oldPermit = structuredClone(map.get('join-restore:permit:' + old.ticketHash))
  assert.equal(await authority.successorCandidate(old, r), null)
  clock += 300001
  advanced = true
  assert.deepEqual(await authority.successorCandidate(old, r), newEvidence)
  const i = newJoinSuccessorIntent(
      old,
      r,
      newEvidence,
      token(),
      clock + 300000,
      clock + 4 * 60 * 60_000,
    ),
    p = { jwt: 'owner', origin: 'owner' }
  await assert.rejects(authority.issueSuccessor({ ...i, receiptDigest: H('0') }, old, r, p))
  await assert.rejects(authority.issueSuccessor(i, old, { ...r, nodeId: 'other' }, p))
  assert.equal(ownerCalls, 0)
  owner = false
  await assert.rejects(authority.issueSuccessor(i, old, r, p))
  owner = true
  const signed = await authority.issueSuccessor(i, old, r, p),
    d = signed.body.decision
  assert.equal(ownerCalls, 2)
  assert.ok(await verifyJoinSuccessor(signed, i, d, keys.publicKey))
  assert.deepEqual(await authority.issueSuccessor(i, old, r, p), signed)
  assert.deepEqual(await authority.recoverSuccessor(old, r), { intent: i, signed })
  assert.equal(ownerCalls, 2)
  await assert.rejects(authority.issueSuccessor({ ...i, newTicketHash: token() }, old, r, p))
  assert.equal(
    await authority.pollSuccessor(
      w,
      r.nodeId,
      d.ticketHash,
      auth('join_challenge_successor', r.nodeId, d.ticketHash),
    ),
    null,
  ) // no active Gate pointer yet
  assert.equal(
    replaceJoinWithSuccessor(store, oldPending, d, {
      oldTicketHash: old.ticketHash,
      newTicketHash: d.ticketHash,
      expiresAt: signed.body.expiresAt,
      restoreExpiresAt: i.restoreExpiresAt,
    }),
    true,
  )
  assert.deepEqual(map.get('database-join-history:' + r.nodeId + ':' + old.ticketHash), oldPending)
  assert.deepEqual(map.get('join-restore:permit:' + old.ticketHash), oldPermit)
  assert.equal(readJoin(store, r.nodeId)?.recipient?.recoveryFingerprint, r.recoveryFingerprint)
  assert.equal(map.get('node:' + r.nodeId), map.get('node:' + r.nodeId))
  assert.equal(
    await authority.pollSuccessor(
      w,
      source,
      d.ticketHash,
      auth('join_challenge_successor', source, d.ticketHash),
    ),
    null,
  )
  assert.deepEqual(
    await authority.pollSuccessor(
      w,
      r.nodeId,
      d.ticketHash,
      auth('join_challenge_successor', r.nodeId, d.ticketHash),
    ),
    signed,
  )
  assert.equal(await policy.poll(r.nodeId, 'poll', d.ticketHash), null) // no possession yet
  assert.equal(await policy.poll(source, 'poll', d.ticketHash), null)
  await possess(d)
  assert.equal((await authority.resumeStatus(d, r)).successorRestorePending, true)
  assert.deepEqual(await authority.successorRestoreAuthorization(r.nodeId, d.ticketHash), {
    intent: successorRestore(i),
    decision: d,
    recipient: r,
  })
  const permit = await policy.poll(r.nodeId, 'poll', d.ticketHash)
  assert.ok(permit?.envelopeCommitted)
  assert.deepEqual(permit.intent, successorRestore(i))
  assert.equal(restoreOwnerCalls, 1) // only original old restore
  assert.deepEqual(await policy.poll(r.nodeId, 'poll', d.ticketHash), permit)
  await assert.rejects(policy.poll(r.nodeId, 'poll', old.ticketHash))
  assert.deepEqual(map.get('join-restore:permit:' + old.ticketHash), oldPermit)
  await assert.rejects(authority.readyLogical(w, source))
  const preview = {
    manifestDigest: d.manifestDigest,
    receiptDigest: d.receiptDigest,
    schemaDigest: H('7'),
    connectorCount: 8,
    customDefinitionCount: 2,
    verifiedAt: clock
  }
  await policy.reportPreview(
    {
      actor: r.nodeId,
      action: 'report-preview',
      ticketHash: d.ticketHash,
      manifestDigest: d.manifestDigest,
      recipientNode: r.nodeId,
      previewDigest: await physicalHex(JSON.stringify(preview))
    },
    preview,
    'proof'
  )
  const pair = await authority.readyLogical(w, source)
  assert.deepEqual(pair.decision, d)
  assert.deepEqual(pair.recipient, r)
  assert.equal(pair.successor?.epoch, 2)
  assert.deepEqual(pair.successor?.oldDecision, old)
  assert.deepEqual(await authority.readyLogical(w, r.nodeId), pair)
  const permitKey = 'join-restore:permit:' + d.ticketHash,
    original = structuredClone(map.get(permitKey)) as any
  store.put(permitKey, { ...original, previewSignature: encode(new Uint8Array(64)) })
  await assert.rejects(authority.readyLogical(w, source))
  store.put(permitKey, original)
  live = false
  await assert.rejects(authority.readyLogical(w, source))
  assert.equal(
    await authority.pollSuccessor(
      w,
      r.nodeId,
      d.ticketHash,
      auth('join_challenge_successor', r.nodeId, d.ticketHash),
    ),
    null,
  )
  assert.equal(await authority.successorRestoreAuthorization(r.nodeId, d.ticketHash), null)
})

test('successor machine route and exact ticket challenge are default off and narrowly proof-bound', async () => {
  const { privateJoinChallengeHTTP } = await import('./join-challenge-http.ts')
  const endpoint = 'https://machine.example/v1/database-join',
    ticket = token(),
    calls: string[] = []
  const authority = {
    challengeSource: async () => null,
    challengeRecipient: async (_w: string, _a: string, _c: unknown, ref?: string) => {
      calls.push(ref ?? 'next')
      return null
    },
    offerChallenge: async () => false,
    answerChallenge: async () => false,
    pollSuccessor: async (_w: string, _a: string, ref: string) => {
      calls.push(ref)
      return null
    },
  }
  const req = (op: string, reference: string) =>
    new Request(endpoint + '/' + op, {
      method: 'POST',
      headers: {
        'Wick-Join-Intent': encode(
          new TextEncoder().encode(
            JSON.stringify({
              action: 'join_challenge_' + op,
              workspace: 'lab',
              actor_node: 'light',
              reference,
            }),
          ),
        ),
        'Wick-Join-Credential': encode(
          new TextEncoder().encode(
            JSON.stringify({
              nodeId: 'light',
              token: 'fixture',
              sequence: 1,
              proof: 'A'.repeat(86),
            }),
          ),
        ),
      },
    })
  const off = privateJoinChallengeHTTP(endpoint, 'lab', authority)
  assert.equal((await off(req('successor', ticket))).status, 403)
  assert.equal((await off(req('recipient', ticket))).status, 403)
  assert.equal(calls.length, 0)
  const on = privateJoinChallengeHTTP(endpoint, 'lab', authority, true)
  assert.equal((await on(req('source', ticket))).status, 403)
  assert.equal((await on(req('successor', 'next'))).status, 403)
  assert.equal(calls.length, 0)
  assert.deepEqual(await (await on(req('successor', ticket))).json(), { successor: null })
  assert.deepEqual(await (await on(req('recipient', ticket))).json(), { challenge: null })
  assert.deepEqual(calls, [ticket, ticket])
})
