# Private snapshot grant authority foundation

This code does not authenticate Internet requests or configure a bucket.
Never add a public route for the grant issuer, verifier, or their Durable
Object storage. No default fetch handler is exported.

## Bindings

- Management/coordinator Worker alone binds the authority service with named
  entrypoint **SnapshotGrantIssuer**. This entrypoint can issue scoped grants,
  revoke an individual reference, revoke a device, or permanently retire a
  dataset ID. Do not bind it to R2, any web UI, or a generic connector.
- The ciphertext Worker binds **SnapshotGrantVerifier** as SYNC_AUTHORITY.
  It only exposes authorizeSnapshot; cannot mint or revoke.
- The authority Worker privately binds **SyncGrantRegistry** as GRANT_REGISTRY
  using a new SQLite Durable Object migration. No grants or storage bindings
  are usable from an HTTP router. One authority instance is for one
  deployment/isolation boundary; use separate services/namespaces for
  staging and production.
- The authority Worker privately binds a trusted **SYNC_POLICY** service.
  That service is not implemented by this change. Without it, issuing a grant
  fails closed. Never implement it with browser-supplied fields or a relay
  that reflects them.

Illustrative bindings only; no deployment configuration or live credentials:

    authority entrypoint: authority-entrypoint.mjs
    GRANT_REGISTRY -> SQLite Durable Object class SyncGrantRegistry
    SYNC_POLICY -> trusted management policy resolver (private RPC)
    coordinator.ISSUER -> authority SnapshotGrantIssuer (private RPC)
    ciphertext.SYNC_AUTHORITY -> authority SnapshotGrantVerifier (private RPC)

## Management policy handoff

After authenticating and authorizing a device in the management registry,
the coordinator must create a short-lived, opaque policy reference to
trusted state. Bind it to the operation, device, workspace, dataset,
object producer, generation, key version, digest, and expected size on
PUT. The caller cannot use this reference as a replacement for device
authentication or to change any of those fields. Neither this policy
reference nor the returned storage grant is sent to a browser or node,
stored in plaintext logs, or made part of a presigned URL.

Resolve and validate the reference on every issuance in
SYNC_POLICY.authorizeSnapshotIssue(intent, policyReference). Over this
private RPC return null to deny, or an independent canonical decision
containing exactly the following:

| Field | Constraint |
| --- | --- |
| action | get or put, authorized separately |
| workspace, dataset, source_node, actor_node | scoped IDs, each 1–128 ASCII letters, digits, dot, underscore or hyphen; no dot-only path components "." and ".." |
| generation | positive JavaScript safe integer |
| key_version | positive uint32; validated and persisted, not a release of any key |
| digest | lowercase SHA-256 hexadecimal |
| byteLength | required for PUT only, matched against the ciphertext limit and the actual adapter request |
| expires_at | absolute Unix milliseconds, strictly in future, no more than 120 seconds from issuance |

The PUT actor must be the producer node. The GET actor must have its own
read permission even if ciphertext for this scope already exists. The
policy resolver must confirm the live actor and scopes, check the approved
dataset generation/key version against authoritative state, and ensure an
authorized backup/receiver policy before issuing. It must derive trusted
metadata rather than accept a node's claimed identity or authorization.
The issuer also checks the returned decision exactly matches its intent
and rechecks expiry and revocation atomically in the SQLite registry.

The R2 store gets an opaque random grant and the digest. Verification returns
only the canonical workspace, dataset, producer, generation and key version.
The key version is validated for manifest publication, not used in the R2 path. The consumer cannot specify a workspace or path. Each grant
is bound to one action and immutable object. Identical retries are allowed
until expiry, which matches the storage layer's idempotent immutable PUTs.
The grant is no substitute for authenticating a recipient or unwrapping a key.

## Revocation, concurrency and limits

Verifying a reference checks the registry every time. The registry stores
only a domain-separated SHA-256 digest of the grant reference. It never
stores the policy reference. Revoking a grant deletes its digest. Revoking a
device atomically denies existing and future grants for its actor ID; re-pair
with a **new** device ID. Revoking that actor does not delete historical
backups or deny other authorized devices' access to those backups. Dataset
retirement permanently fences the workspace/dataset pair. Use individual
grant revocation or policy changes for non-permanent scope updates.
Management revocation must synchronously invoke this fence or durably
hold the device in a revoked/denied state and retry the authority update.
Before enabling, define how a permission downgrade revokes any existing
grants; new issuance checks alone are insufficient.

An R2 request whose check completed just before revoke can still reach R2.
That cannot be made atomic across a Durable Object and R2. Never use this
check as permission to publish a manifest or release a decrypt key. The
publisher must recheck authorization and a trusted storage receipt before
committing the visible manifest, and a receiving node needs separate key
authorization. Revocation cannot recall ciphertext already delivered.

Expired grants fail regardless of pruning; the next successful issue removes
expired records in the commit. A hard 4096-active-grant ceiling is a simple
staging resource bound, not a storage quota, rate limiter, or availability
guarantee. Tombstones are intentionally durable. Add upstream rate limits,
quota reservation/reconciliation, and operational retention before staging.

## Local verification

    node --test plugins/service/control_plane/sync/authority.test.mjs
    node --check plugins/service/control_plane/sync/authority-entrypoint.mjs
    WORKERD_BIN=/path/to/workerd node plugins/service/control_plane/sync/authority-smoke.mjs

Node's bundled SQLite exercises actual transactions; the adapter test uses a
local mock R2 binding. The loopback Workerd smoke tests real named RPC
bindings, private SQLite Durable Object storage, verifier capability separation
and immediate revocation after issuance. It uses a synthetic policy stub and
ephemeral state. These checks do not deploy, verify a live Access
application, configure policy issuance, or test real R2 durability or quotas.
