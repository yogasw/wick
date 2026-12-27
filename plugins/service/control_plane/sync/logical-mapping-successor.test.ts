import test from 'node:test'
import assert from 'node:assert/strict'
import type { Store } from '../worker/src/types.ts'
import type { DatabaseJoinDecision, JoinRecipient } from '../worker/src/database-join.ts'
import { parseRecoveryPublic } from '../worker/src/database-join.ts'
import { encode, token } from '../worker/src/auth.ts'
import { goJSON } from './logical-apply-permit.ts'
import { createLogicalPolicy } from './logical-policy.ts'
import { createCohortIssuer } from './logical-cohort.ts'
import {
  createLogicalMappingRegistry,
  normalizeApproval,
  type CatalogPair,
  type MappingOwnerProposal
} from './logical-mapping-registry.ts'
const H = (v: string) => v.repeat(64)
const hash = async (v: Uint8Array | string) =>
  Buffer.from(
    await crypto.subtle.digest('SHA-256', typeof v === 'string' ? new TextEncoder().encode(v) : v)
  ).toString('hex')
async function fixture() {
  let values = new Map<string, unknown>(),
    clock = 1798080000000,
    live = true
  const store: Store = {
    atomic(fn) {
      const snapshot = structuredClone(values)
      try {
        return fn(store)
      } catch (e) {
        values = snapshot
        throw e
      }
    },
    get<T>(k: string) {
      return structuredClone(values.get(k)) as T | undefined
    },
    put(k, v) {
      values.set(k, structuredClone(v))
    },
    remove(k) {
      values.delete(k)
    },
    list(prefix, limit = 1000) {
      return structuredClone(
        [...values].filter(([k]) => k.startsWith(prefix)).slice(0, limit)
      ) as any
    }
  }
  const w = 'lab',
    source = 'kilo',
    recipient = 'light',
    graph = H('a')
  const makeKey = () =>
    crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
  const owner = await makeKey(),
    receipt = await makeKey(),
    remote = await makeKey()
  const der = async (k: CryptoKey) => new Uint8Array(await crypto.subtle.exportKey('spki', k))
  const fp = async (k: CryptoKey) => hash(await der(k))
  const recovery = await parseRecoveryPublic(encode(new Uint8Array(1216).fill(7)))
  assert.ok(recovery)
  const r: JoinRecipient = { nodeId: recipient, fingerprint: token(), ...recovery }
  const old: DatabaseJoinDecision = {
    workspace: w,
    sourceNode: source,
    graphId: graph,
    dataset: 'all',
    strategy: 'logical-merge',
    generation: 1,
    keyEpoch: 1,
    manifestDigest: H('1'),
    receiptDigest: H('2'),
    ticketHash: token(),
    expiresAt: clock - 1000,
    signature: 'old'
  }
  const fresh: DatabaseJoinDecision = {
    ...old,
    keyEpoch: 3,
    manifestDigest: H('3'),
    receiptDigest: H('4'),
    ticketHash: token(),
    expiresAt: clock + 300000,
    signature: 'new'
  }
  const oldPair: CatalogPair = { decision: old, recipient: r }
  const newPair: CatalogPair = {
    decision: fresh,
    recipient: r,
    successor: { oldDecision: old, epoch: 2, previewSHA256: H('5') }
  }
  const records = [{ dataset: 'connector', id: H('6') }]
  const registry = createLogicalMappingRegistry({
    store,
    workspace: w,
    graph,
    receiptFingerprint: await fp(receipt.publicKey),
    remoteFingerprint: await fp(remote.publicKey),
    ownerPin: owner.publicKey,
    ownerFingerprint: await fp(owner.publicKey),
    requireCandidate: true,
    live: async () => live,
    now: () => clock
  })
  const oldDigest = await hash(goJSON(oldPair))
  const newDigest = await hash(goJSON({ decision: fresh, recipient: r }))
  const catalog = (node: string, epoch: number) => ({
    workspace: w,
    graph,
    node,
    epoch,
    keys: records
  })
  async function proposal(node: string, epoch: number): Promise<MappingOwnerProposal> {
    const grant = await makeKey()
    return {
      approval: {
        workspace: w,
        graph,
        node,
        epoch,
        recoveryFingerprint: r.recoveryFingerprint,
        policySHA256: epoch === 1 ? H('7') : H('8'),
        grantFingerprint: await fp(grant.publicKey),
        receiptFingerprint: await fp(receipt.publicKey),
        remoteFingerprint: await fp(remote.publicKey),
        recordKeys: records
      },
      grantPublicDER: encode(await der(grant.publicKey)),
      recoveryPublic: r.recoveryPublic
    }
  }
  async function approve(p: MappingOwnerProposal) {
    return {
      ...p,
      signature: encode(
        new Uint8Array(
          await crypto.subtle.sign(
            { name: 'ECDSA', hash: 'SHA-256' },
            owner.privateKey,
            new TextEncoder().encode(
              'wick/replica-owner-policy/v1\0' + goJSON(normalizeApproval(p.approval))
            )
          )
        )
      )
    }
  }
  const oldProposals = await Promise.all([proposal(source, 1), proposal(recipient, 1)])
  for (const node of [source, recipient]) await registry.catalog(oldPair, node, catalog(node, 1))
  for (const p of oldProposals) await registry.propose(w, p.approval.node, p, oldPair)
  return {
    store,
    registry,
    w,
    graph,
    source,
    recipient,
    oldPair,
    newPair,
    oldProposals,
    oldDigest,
    newDigest,
    catalog,
    proposal,
    approve,
    setLive: (v: boolean) => (live = v),
    setClock: (v: number) => (clock = v)
  }
}
test('exact successor archives both unapproved old rows atomically and issues only new epoch approvals', async () => {
  const f = await fixture(),
    { registry: r, source: s, recipient: n, store, w } = f
  const before = [s, n].map((node) => [
    store.get('mapping:catalog:' + node),
    store.get('mapping:candidate:' + node)
  ])
  await assert.rejects(r.propose(w, s, f.oldProposals[0], f.newPair))
  await r.catalog(f.newPair, s, f.catalog(s, 2))
  for (let i = 0; i < 2; i++) {
    const node = [s, n][i],
      prefix = 'mapping:history:' + f.oldDigest + ':' + node + ':'
    assert.deepEqual(store.get(prefix + 'catalog'), before[i][0])
    assert.deepEqual(store.get(prefix + 'candidate'), before[i][1])
  }
  assert.deepEqual(await r.catalogUnion(f.newPair, s), { status: 'waiting', keys: [] })
  await assert.rejects(r.catalog(f.oldPair, n, f.catalog(n, 1)))
  await assert.rejects(r.register(await f.approve(f.oldProposals[1]), f.oldPair))
  await r.catalog(f.newPair, n, f.catalog(n, 2))
  await r.catalog(f.newPair, s, f.catalog(s, 2))
  assert.equal((await r.catalogUnion(f.newPair, n)).status, 'ready')
  assert.equal((await r.candidates(w, f.newPair)).length, 0)
  const p = await f.proposal(s, 2)
  await assert.rejects(
    r.propose(
      w,
      s,
      { ...f.oldProposals[0], approval: { ...f.oldProposals[0].approval, epoch: 2 } },
      f.newPair
    )
  )
  await r.propose(w, s, p, f.newPair)
  const q = await f.proposal(n, 2)
  await r.propose(w, n, q, f.newPair)
  assert.equal((await r.candidates(w, f.newPair)).length, 2)
  await r.register(await f.approve(p), f.newPair)
  await assert.rejects(r.joinPlan(f.newPair.decision, f.newPair.recipient, f.newPair))
  await r.register(await f.approve(q), f.newPair)
  assert.equal(
    (await r.joinPlan(f.newPair.decision, f.newPair.recipient, f.newPair)).grant.epoch,
    2
  )
  await assert.rejects(r.joinPlan(f.oldPair.decision, f.oldPair.recipient, f.oldPair))
  await assert.rejects(r.approved(w, s, f.oldProposals[0].approval.policySHA256, f.oldPair))
  assert.equal((await r.approved(w, s, p.approval.policySHA256, f.newPair)).approval.epoch, 2)
  const policyDeps = {
    store,
    workspace: w,
    graphId: f.graph,
    verifiedPossession: async () => true,
    sourceEvidence: async () => ({
      ...f.newPair.decision,
      recoveryFingerprint: p.approval.recoveryFingerprint,
      policyEpoch: 3
    }),
    authorizeMappings: (g: import('./logical-policy.ts').LogicalJoinGrant) =>
      r.authorizeMappings(g, f.newPair),
    successorScope: (g: import('./logical-policy.ts').LogicalJoinGrant) =>
      g.decision.sourceNode === s && g.recipient.nodeId === n,
    live: async () => true
  }
  const policy = createLogicalPolicy(policyDeps)
  const grant = (await r.joinPlan(f.newPair.decision, f.newPair.recipient, f.newPair)).grant
  await assert.rejects(
    createLogicalPolicy({ ...policyDeps, successorScope: undefined }).grantJoin(grant)
  )
  assert.equal(await r.authorizeMappings(grant), false)
  assert.equal(await r.authorizeMappings({ ...grant, epoch: 3 }, f.newPair), false)
  const signer = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, [
    'sign',
    'verify'
  ])
  const issuerDeps = {
    workspace: w,
    graph: f.graph,
    readyLogical: async () => f.newPair,
    joinPlan: () => r.joinPlan(f.newPair.decision, f.newPair.recipient, f.newPair),
    grantJoin: (g: import('./logical-policy.ts').LogicalJoinGrant) => policy.grantJoin(g),
    sign: async (body: string) =>
      encode(
        new Uint8Array(
          await crypto.subtle.sign(
            { name: 'ECDSA', hash: 'SHA-256' },
            signer.privateKey,
            new TextEncoder().encode(body)
          )
        )
      ),
    verify: (body: string, signature: string) =>
      crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        signer.publicKey,
        Buffer.from(signature, 'base64url'),
        new TextEncoder().encode(body)
      )
  }
  await assert.rejects(
    createCohortIssuer({
      ...issuerDeps,
      readyLogical: async () => ({ decision: f.newPair.decision, recipient: f.newPair.recipient })
    }).issue(w, s)
  )
  const cohort = await createCohortIssuer(issuerDeps).issue(w, s)
  assert.equal(cohort.claims.epoch, 2)
  assert.equal((await policy.grantJoin(grant)).status, 'already_granted')
  await assert.rejects(policy.grantJoin({ ...grant, epoch: 3 }))
  const recipients = cohort.claims.members.map((m) => ({
    node: m.node,
    recoveryFingerprint: m.recoveryFingerprint,
    grantEpoch: m.grantEpoch,
    envelopeSHA256: H('9'),
    envelopeBytes: 100
  }))
  const publication = {
    graphId: f.graph,
    revision: {
      workspace: w,
      key: grant.records[0],
      actor: s,
      seq: 1,
      epoch: 2,
      parents: null,
      deleted: false,
      blob_sha: H('9')
    },
    revisionId: H('8'),
    cipherBytes: 100,
    recipients
  }
  assert.equal(await policy.authorize(publication, recipients[0], 'publish'), true)
  assert.equal(
    await policy.authorize(
      { ...publication, revision: { ...publication.revision, epoch: 1 } },
      { ...recipients[0], grantEpoch: 1 },
      'publish'
    ),
    false
  )
})
test('old approved mapping, unrelated old catalog, revoke or conflicting successor deny without archive', async () => {
  for (const fault of ['approved', 'catalog', 'revoked', 'identity', 'candidate']) {
    const f = await fixture(),
      { registry: r, source: s, recipient: n, store } = f
    if (fault === 'approved') await r.register(await f.approve(f.oldProposals[0]), f.oldPair)
    if (fault === 'catalog')
      store.put('mapping:catalog:' + n, { pairDigest: H('9'), catalog: f.catalog(n, 1) })
    if (fault === 'revoked') r.revokeNode(f.w, n)
    if (fault === 'identity') f.setLive(false)
    if (fault === 'candidate')
      store.put('mapping:candidate:' + n, {
        proposal: { ...f.oldProposals[1], approval: { ...f.oldProposals[1].approval, epoch: 4 } },
        expiresAt: 1798080000001
      })
    const old = store.get('mapping:catalog:' + s)
    await assert.rejects(r.catalog(f.newPair, s, f.catalog(s, 2)))
    assert.deepEqual(store.get('mapping:catalog:' + s), old)
    assert.equal(store.list('mapping:history:', 100).length, 0)
    assert.equal(store.list('mapping:successor-fence:', 100).length, 0)
  }
  const f = await fixture()
  await f.registry.catalog(f.newPair, f.source, f.catalog(f.source, 2))
  await assert.rejects(
    f.registry.catalog(
      { ...f.newPair, successor: { ...f.newPair.successor!, previewSHA256: H('9') } },
      f.recipient,
      f.catalog(f.recipient, 2)
    )
  )
})
