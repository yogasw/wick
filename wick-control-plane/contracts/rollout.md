# Control Plane integration gates

The branch is based on the hybrid PQ encryption PR. Existing Wick boot and
Secure Exchange configuration are untouched. The modules in this directory
are intentionally opt-in and must not be advertised as a production service.

| Gate | Implemented here | Evidence still needed |
|---|---|---|
| Preview | Read-only SQLite schema, explicit scope selectors, connector config and ACL blockers | Full catalog from supported migrations and a schema drift policy |
| Pairing / commands | Management Worker, scoped payload protocol, Go enrollment/heartbeat client against TLS fixtures | Real Access issuer/session and MFA deployment, durable enrollment/sequence state, idempotent command execution and two-device test |
| KMS | Local compatible provider and isolated approval state | Verified binding from management identity to key RPC, session-bound HPKE unwrap, cross-runtime compatibility and isolated boot/rollback |
| Credential transfer | Explicit owner mapping and fenced refresh policy | Export/import real row projections, authenticated envelope, database transactions, audited disabled-then-enable flow, revoke at providers |
| Snapshot | Bounded payload encryption, signed receiver grant, replay staging and SQLite transactional outbox/checkpoint | Consistent live DB snapshot capture, filtered relational export, trusted manifest authority and runtime wiring; production import and isolated restore validation |
| Storage | Internal R2 storage boundary when paired with a grant authority | Verified production binding, retention/retry and scoped read/restore test |
| UI | Dashboard prototype | Connect production API with accurate pending/error states, accessibility review and no fixture success in production |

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
