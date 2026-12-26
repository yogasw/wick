# Private database join authority contract

The Gate registry can stage an exact database join without a second owner
action. It does not implement source custody or artifact recovery by itself.

* The owner submits a same-origin authenticated `POST /v1/pairings` with
  `mode: "invite", database: "join", sourceNode, dataset, strategy, label`.
* Only an explicitly configured production graph with proof-v1 ingress, private
  chunk publisher/recipient, private envelope publisher/recipient, and a
  private `DATABASE_JOIN_AUTHORITY` binding can issue a join invitation.
  The private authority independently validates the original owner proof,
  current authorized custody, and the exact signed source receipt, and
  signs the immutable decision (strategy, receipt/manifest digest, generation,
  key epoch, graph, workspace, dataset, source, ticket hash, expiration).
* The existing one-paste `wickpair1` opaque invitation resolves this signed,
  private decision; it contains no recovery key or storage grant. The ticket
  is hashed in the registry, verified and consumed once. It is not a JWT;
  the signed authorization is deliberately retained server-side.
* Enrollment verifies the new proof-v1 device signing key and atomically
  records the unique claim against the fresh recipient. The source signing
  identity cannot claim the invitation.
* A machine heartbeat may include `joinRecoveryPublic` (canonical base64url,
  1216-byte X-Wing public key). The enrolled signing key signs the exact
  request body and sequence, binding the recovery public key. The registry
  computes the recovery fingerprint and records it exactly once. Changed
  keys, stale proof sequences, expired unclaimed authorizations, revocations
  and changed graph identity fail closed.
* Only then can the registry request private authority `queueJoin`, passing the
  signed decision and durable exact enrolled recipient. The private authority
  independently verifies signature, current custody and source/recipient
  eligibility, durably reserves a recovery-private-key possession challenge,
  and only after verified response may acknowledge artifact preparation.
  An authority acknowledgement must echo exact ticket hash, receipt digest,
  recipient and recovery fingerprint. Registry reports `awaiting-recovery-proof`
  before possession and `awaiting-artifact` afterward, not restore or sync success.
* No new storage grant, public key-envelope write route, raw key or
  ciphertext reuse is authorized by this registry implementation. Completed
  artifact/receipt delivery and detached restore are separate capabilities.
  The source/custody must use the exact original committed baseline, not
  capture a new current DB or reuse a receipt pinned to another receiver.

The strategy is mandatory and signed. `empty-bootstrap` authorizes only
a detached recovery artifact to initialize an empty eligible installation;
`logical-merge` authorizes staged logical reconciliation with an existing
database. A physical snapshot is diagnostic input, never a replacement DB
for a merge. A merge must preserve both original databases, maintain globally
stable entity identifiers, track per-device revisions and tombstones, and
detect concurrent edits without silent last-writer-wins. Device-local
identity, pairing/signing keys, local paths, instance IDs, operational
counters and local sessions are excluded. Credential synchronization needs
separately scoped encrypted rewrap and recipient custody, not raw secrets or
copying another device's vault keys. Settings need explicit syncable fields;
operations remain disabled until deterministic conflict and two-way delta
replay tests pass. The private authority must deny an unsupported strategy.

See [logical merge pilot](../internal/logicalmerge/README.md) for the causal reconciliation semantics and detached durable SQLite ledger with narrow Wick metadata projection. Live application writes and credential transfer remain disabled.

The current branch provides the private registry, recovery-possession
challenge and native delivery runner. Actual owner/source custody services,
source artifact producer, production supervisor and live core import remain
to be integrated. Do not configure `GATE_DATABASE_JOIN_ENABLED=true` in a live
deployment until that graph exists and has passed real synthetic end-to-end
tests. The dashboard intentionally does not offer an enabled Join action.

## Recovery private-key possession (default off)

The private `JoinAuthorityRegistry` now durably reserves a short exact
challenge when the verified recipient claim is queued. Gate reports
`awaiting-recovery-proof`, not `awaiting-artifact`, until possession succeeds.
An enrolled source polls a proof-bound job and uses the exact recipient X-Wing
public key to encrypt a fresh random 32-byte challenge. The private authority
stores only opaque ciphertext and SHA-256 of the expected derived answer. The
recipient independently verifies the signed join decision against a pinned
public authority key, decapsulates with its own recovery private key, and
answers via its own proof-v1 device identity. Wrong recipient, substituted
scope, expired challenge, reused/changed offer, revocation or missing current
owner/source custody fails closed. The approved source is trusted not to leak
its synthetic challenge/answer; no credential or DB bytes are included. The
private `verifiedPossession` capability is only evidence for the separately
reviewed artifact/policy runner; it issues no storage grant. Proof remains valid
only while exact enrollment and owner/source authorization remain current.

Gate machine endpoints are exact POST `/v1/database-join/{source,recipient,offer,answer}`,
sharing the existing machine rate limiter. They require both join and
`GATE_JOIN_CHALLENGE_INGRESS_ENABLED=true`, proof-v1 and private named challenge
binding; owner origin is denied. `RegistryJoinIdentity` checks the exact
pending recipient record at the Gate registry using a private-only DO path.
A logical-merge invitation additionally requires the logical machine transport
binding and explicit flag. Missing challenge/transport graph cannot offer a
working join. Unverified challenges retry automatically on the same claimed
invitation (bounded to three trials and 30 minutes); expiration is a distinct
state, not pairing or restore success. Never silently re-pair an existing node.

`database-join-entrypoint.ts` defines separate named private authority,
challenge, possession verifier and revocation capabilities. Its graph must
bind a real independently authenticated owner policy, verified source custody,
`RegistryJoinIdentity`, and the existing proof-v1 identity verifier; use a
unique private authority signing key. No public routes or preview URLs. The
native `RunJoinProofTick` services pending source/recipient tasks with exact
HTTPS proof, pinned key and independently resolved owner policy. Production
supervisor provisioning (authority pin and recipient recovery identity),
actual source receipt/custody verifier and logical policy/import adapters,
revocation fanout bindings, and provider-backed two-device tests remain to be connected.
No production flag is changed by the implementation. Local Workerd SQLite DO
and named RPC tests use isolated authorization fixtures; Go TLS tests use real
X-Wing challenge/response with separate device signing and recovery keys.

Revocation now durably records required `join` and `logical` fences whenever their graph or bindings are configured. Later disabling flags cannot clear outstanding revocations. Gate reports propagation complete only after every required private service acknowledges the exact workspace and node.

`JoinBaselineEvidence` is now a private metadata-only capability on the
existing chunk authority. It returns the exact committed same-node source
baseline's manifest/receipt digest, generation, epoch and recovery
fingerprint only for the approved production graph and exact dataset. It
rechecks live node, owner rule, pinned envelope and unchanged current head
before responding. It does not read R2 bytes, renew a receipt or grant
recovery access. The trusted source-custody service must combine this evidence
with independently verified local custody and owner-approved join scope; a
backup receipt by itself does not prove the source can decrypt or share it.

## Resume an existing claimed Join

In reviewed passkey Join mode, the owner can request a purpose-separated,
one-use Resume Join ceremony from the existing pairing challenge/commit
routes. The Gate derives the resume intent from the retained claim, binding
the original decision signature, ticket hash, source, recipient enrollment
fingerprint, recovery fingerprint and receipt digest. The authority and
baseline owner signer independently consume that exact approval and recheck
the current source receipt and live enrolled claim; a revoked, modified or
already verified claim cannot be reset. A resumed source delegation has a
separate signature domain, exact recipient and recovery fingerprint, and
bounded 30-minute lifetime. The updated native source verifier accepts it
only for the corresponding proof-bound recovery challenge; the recipient
continues to verify the unchanged original signed decision. A fresh
challenge ID fences all prior offers and answers. No pairing token, new
device, namespace, grant, recovery key or application data is created by
resuming. Private state and counters remain intact.
