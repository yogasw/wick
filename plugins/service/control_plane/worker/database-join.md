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
* Only then can the registry request private authority `queue`, passing the
  signed decision and durable exact enrolled recipient. The private authority
  independently verifies signature, current custody and source/recipient
  eligibility, performs a recovery-private-key possession challenge, and
  durably/idempotently schedules recipient-specific artifact generation.
  A provider acknowledgement must echo the exact ticket hash, receipt
  digest, recipient and recovery fingerprint. Registry reports
  `awaiting-artifact`, not restore or sync success.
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

The current branch provides the registry contract and tests with an isolated
private-authority fixture. The private authority, native recovery-private-key
challenge, source artifact producer and detached recipient runner remain to
be integrated. Do not configure `GATE_DATABASE_JOIN_ENABLED=true` in a live
deployment until that graph exists and has passed real synthetic end-to-end
tests. The dashboard intentionally does not offer an enabled Join action.
