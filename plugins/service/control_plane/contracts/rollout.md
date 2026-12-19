# Control Plane integration gates

The branch is based on the hybrid PQ encryption PR. Existing Wick boot and
Secure Exchange configuration are untouched. The modules in this directory
are intentionally opt-in and must not be advertised as a production service.

| Gate | Implemented here | Evidence still needed |
|---|---|---|
| Preview | Read-only SQLite schema, explicit scope selectors, connector config and ACL blockers | Full catalog from supported migrations and a schema drift policy |
| Pairing / commands | Management Worker, scoped payload protocol, Go enrollment/heartbeat and pinned read-only command poll against TLS fixtures, optional SQLite request counter, and two authorized node identities exercised through local Workerd | Real Access issuer/session and MFA deployment, OS keystore integration and restart on real node, durable command-ID replay fence, fresh dispatch policy and idempotent execution |
| KMS | Local compatible provider, isolated approval state, and exact bundle-wire interoperability demonstrated with synthetic keys in Go/local Workerd | Verified binding from management identity to key RPC, session-bound HPKE unwrap, browser/MFA and Worker resource limits, isolated boot/rollback |
| Credential transfer | Explicit mapping and refresh fencing; named master-encrypted fields rewrapped between synthetic Wick vaults; scope-bound envelope and opt-in destination quarantine with transactional replay fence | Verified production ACL and vault resolution, transfer key distribution and transactional replay/revoke, disabled-first transactional writes, refresh handover and provider revocation |
| Snapshot | Bounded and streaming SQLite WAL capture, signed receiver grants, transactional outbox/checkpoint; fresh isolated offline install checks structure, schema digest and foreign keys; bounded orchestration verified with mock storage, persistent encrypted retry spool and ciphertext-only SQLite quarantine | Filtered relational export, real grant/manifest adapter, streaming transport and retention; no production Wick activation, key-binding validation or runtime wiring verified |
| Storage | Internal storage boundary plus a private exact-scope staging adapter, opt-in enrolled-node authentication and a separate staged readback/manifest CAS | Dynamic dataset ACLs, in-flight grant fencing across services, verified R2 binding, retention/retry, an R2 lifecycle rule expiring orphaned `wick-snapshot-stream-stage/` multipart attempts (a lost `complete()` ACK leaves one behind, up to 160 MiB each) and scoped read/restore test |
| UI | Dashboard prototype, opt-in owner read of nodes/audit, and explicit node revoke with readback via the local management API | Real staging ingress and MFA, approval/restore mutations, complete UX acceptance |

## Local request-counter persistence

Pairing still yields an in-memory client session. Provision a dedicated
persistent SQLite counter DB, with FULL (or EXTRA) synchronous writes and
persistent journaling, before enrollment. Initialize a counter only after
verifying that a newly enrolled node ID matches the reply; the first heartbeat
must fail if it has no local counter. Counters carry no bearer or private key.
Commit a number before sending its request; a lost response may create a
gap, not reuse. Do not include this DB in backup/sync or roll it back. If
counter storage is lost after enrollment, revoke and re-enroll; this branch
can encrypt its bearer into a caller-managed, scope-bound session envelope.
This branch does not ship OS keystore or file provisioning. Keep the small
local wrapping key outside the envelope and backup scope, and verify online
via heartbeat on every resume; do not assume local decryption means live
authorization.

## End-to-end acceptance

1. Provision isolated Cloudflare projects and test identities, with separate
   deploy rights for the management and key services. Verify budgets first.
2. Pair two isolated nodes. Exercise lost pairing response and expired code,
   signed command deduplication, offline behavior and revocation.
3. On both Wick Core and Secure Exchange verify the same shared-recipient
   format as the parent PR, including wrong session, expired/replayed
   approval, dependency failure, failed migration, no local fallback and
   confirmed decryption after restart. Test the original-reader rollback.
4. Generate synthetic connector accounts. Preview the scope and required
   relational projections. Backup encrypted data without granting node
   access. Separately share the approved subset with the second node and
   test wrong owner, token rotation, old generation, corruption and revoke.
5. Run full and filtered restore into isolated receivers. Compare integrity,
   row counts, conflict outcome, source/target ownership and checkpoint.
   Collect timing, CPU/memory, R2 operations and audit evidence. A green
   health check does not satisfy any migration gate.
6. Validate dashboard journeys on phone and desktop against the real staging
   service. Record exact SHAs and build provenance, then seek separate
   approval for a limited production pilot. No automatic key retirement.
