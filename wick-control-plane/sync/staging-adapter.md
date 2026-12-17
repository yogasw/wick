# Private staging snapshot adapter

Bind `StagingSnapshotCoordinator` only to a trusted staging caller. Bind
`StagingSnapshotPolicy` to the authority's `SYNC_POLICY` binding. The
coordinator needs `SNAPSHOT_ISSUER` pointing to `SnapshotGrantIssuer` and
`CIPHERTEXT` pointing to `CiphertextService`. No HTTP fetch handler or
public route is exported. Do not expose either named service to browsers.

Set `SYNC_STAGING_ENABLED=true` only for synthetic staging data, with
`WORKSPACE_ID` and `SYNC_STAGING_INTENTS` set to a JSON array of exact
single-object snapshot intents (see authority.md). Both entrypoints need the
same 32-byte base64url HMAC Worker secret `SYNC_STAGING_POLICY_KEY`, separate
from all signing and encryption material. Configure the coordinator's
Access issuer, application audience and owner subject using the management
Worker's existing names. The owner JWT is verified before issuing the
private reference; it is never sent to the authority or ciphertext service.

The allowlist binds the static actor/source IDs, object digest, generation,
key version, action and PUT size. This adapter does not implement live node
enrollment, dynamic dataset sharing, backup manifest publication, key
release, or a trusted public ingress. Revoke remains enforced by the
authority's durable node/dataset fences. Staging references expire within
10 seconds; the deterministic policy proof can authorize repeat issuance for that exact
intent in that window, and is not a one-time grant. No live identity or
epoch fencing is performed by the static allowlist. The coordinator
attempts to revoke a reference after each storage result.

Run `node --test staging-adapter.test.mjs` in this directory. The test signs
synthetic Access JWTs and runs the real grant registry against local SQLite;
it supplies a fake ciphertext binding and does not configure a bucket.

For the actual private binding smoke with local Workerd, run

    WORKERD_BIN=/path/to/workerd node staging-smoke.mjs

The smoke uses a synthetic JWKS, a SQLite Durable Object and a fake ciphertext
service. It verifies denial after source-node revocation without a real R2 bucket.
