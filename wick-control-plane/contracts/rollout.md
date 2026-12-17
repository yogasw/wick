# Control Plane integration gates

The branch is based on the hybrid PQ encryption PR. Existing Wick boot and
Secure Exchange configuration are untouched. The modules in this directory
are intentionally opt-in and must not be advertised as a production service.

| Gate | Implemented here | Evidence still needed |
|---|---|---|
| Preview | Read-only SQLite schema, explicit scope selectors, connector config and ACL blockers | Full catalog from supported migrations and a schema drift policy |
| Pairing / commands | Management Worker, scoped payload protocol, Go enrollment/heartbeat client against TLS fixtures, optional SQLite request counter | Real Access issuer/session and MFA deployment, protected enrollment secrets and resumable session, idempotent command execution and two-device test |
| KMS | Local compatible provider, isolated approval state, and exact bundle-wire interoperability demonstrated with synthetic keys in Go/local Workerd | Verified binding from management identity to key RPC, session-bound HPKE unwrap, browser/MFA and Worker resource limits, isolated boot/rollback |
| Credential transfer | Explicit mapping and refresh fencing; named master-encrypted ordinary connector fields rewrapped between synthetic Wick vaults behind dual ACL checks | Verified production ACL and vault resolution, authenticated field/owner/epoch envelope, disabled-first transactional writes, refresh handover and provider revocation |
| Snapshot | Bounded and streaming SQLite WAL capture, signed receiver grants, transactional outbox/checkpoint; bounded orchestration verified with mock storage and a ciphertext-only SQLite quarantine | Filtered relational export, real grant/manifest adapter, streaming transport and retention; no installed restore, application integrity or runtime wiring verified |
| Storage | Internal R2 storage boundary when paired with a grant authority | Verified production binding, retention/retry and scoped read/restore test |
| UI | Dashboard prototype | Connect production API with accurate pending/error states, accessibility review and no fixture success in production |

## Local request-counter persistence

Pairing still yields an in-memory client session. Provision a dedicated
persistent SQLite counter DB, with FULL (or EXTRA) synchronous writes and
persistent journaling, before enrollment. Initialize a counter only after
verifying that a newly enrolled node ID matches the reply; the first heartbeat
must fail if it has no local counter. Counters carry no bearer or private key.
Commit a number before sending its request; a lost response may create a
gap, not reuse. Do not include this DB in backup/sync or roll it back. If
counter storage is lost after enrollment, revoke and re-enroll; this branch
does not yet resume credentials stored in an OS-protected keystore.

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
